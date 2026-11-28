// Package jitter holds the adaptive deadline queue. Each track's packets are
// buffered until their arrival time plus the current adaptive target has
// passed, then released in extended-sequence order. Sequence wrap, reorder
// and duplicates are handled deterministically. The target is clamped to
// [20ms, 120ms] and adjusted from a windowed quantile of transit jitter.
package jitter

import (
	"sort"

	"fieldpost/internal/timeline"
)

// Default clamps for the adaptive target, in nanoseconds.
const (
	MinTargetNs = 20_000_000
	MaxTargetNs = 120_000_000
	windowSize  = 64
)

// Entry is one drained element: either a packet or a loss marker for a
// sequence position whose deadline expired without the packet arriving.
type Entry struct {
	ExtSeq int64
	Value  any // nil when Lost
	Lost   bool
}

type item struct {
	sendNs    int64
	arrivalNs int64
	value     any
}

// Queue is a per-track adaptive jitter buffer.
type Queue struct {
	target   int64
	head     int64 // next extended sequence to emit
	maxExt   int64 // highest extended sequence ever pushed
	started  bool
	emitted  bool // any entry emitted: head can no longer rebase
	buf      map[int64]item
	maxArr   int64
	prevTr   int64
	hasPrev  bool
	window   []int64
	Lost     int
	DupCount int
}

// New returns a queue starting at the default minimum target.
func New() *Queue {
	return &Queue{target: MinTargetNs, buf: make(map[int64]item)}
}

// Target returns the current adaptive target in nanoseconds.
func (q *Queue) Target() int64 { return q.target }

// Push inserts one packet. sendNs is the sender-side media time used for
// transit estimation. Duplicates (already emitted or buffered) are dropped
// and counted; wrap of the 16-bit sequence space is resolved against the
// current head.
func (q *Queue) Push(seq uint16, sendNs, arrivalNs int64, value any) {
	var ext int64
	if !q.started {
		ext = int64(seq)
		q.head = ext
		q.started = true
	} else {
		ext = timeline.ExtendSeq16(q.head, seq)
	}
	if ext < q.head {
		if !q.emitted {
			// Startup reorder: the first packet seen was not the stream
			// base; rebase the head downwards before anything emitted.
			q.head = ext
		} else {
			q.DupCount++
			return
		}
	}
	if _, ok := q.buf[ext]; ok {
		q.DupCount++
		return
	}
	if ext > q.maxExt {
		q.maxExt = ext
	}
	q.buf[ext] = item{sendNs: sendNs, arrivalNs: arrivalNs, value: value}
	if arrivalNs > q.maxArr {
		q.maxArr = arrivalNs
	}
	q.observe(arrivalNs - sendNs)
}

// observe folds one transit sample into the adaptive target.
func (q *Queue) observe(transit int64) {
	if q.hasPrev {
		d := transit - q.prevTr
		if d < 0 {
			d = -d
		}
		q.window = append(q.window, d)
		if len(q.window) > windowSize {
			q.window = q.window[1:]
		}
		q.target = clamp(2*quantile(q.window, 0.95), MinTargetNs, MaxTargetNs)
	}
	q.prevTr = transit
	q.hasPrev = true
}

// Drain emits every entry whose deadline (arrival + target) has passed by
// nowNs, in extended-sequence order. A missing head is skipped (marked lost)
// once the most recent arrival is older than the target.
func (q *Queue) Drain(nowNs int64) []Entry {
	var out []Entry
	for q.started && q.head <= q.maxExt {
		it, ok := q.buf[q.head]
		if ok {
			if it.arrivalNs+q.target > nowNs {
				break
			}
			q.emitted = true
			delete(q.buf, q.head)
			out = append(out, Entry{ExtSeq: q.head, Value: it.value})
		} else {
			if q.maxArr+q.target > nowNs {
				break
			}
			q.Lost++
			out = append(out, Entry{ExtSeq: q.head, Lost: true})
		}
		q.emitted = true
		q.head++
	}
	return out
}

// Flush emits everything remaining in sequence order at end of capture.
func (q *Queue) Flush() []Entry {
	var out []Entry
	for q.started && q.head <= q.maxExt {
		it, ok := q.buf[q.head]
		if ok {
			delete(q.buf, q.head)
			out = append(out, Entry{ExtSeq: q.head, Value: it.value})
		} else {
			q.Lost++
			out = append(out, Entry{ExtSeq: q.head, Lost: true})
		}
		q.emitted = true
		q.head++
	}
	return out
}

// Pending reports how many packets are still buffered.
func (q *Queue) Pending() int { return len(q.buf) }

func clamp(v, lo, hi int64) int64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// quantile returns the p-quantile (nearest-rank) of a copy of the window.
func quantile(window []int64, p float64) int64 {
	if len(window) == 0 {
		return 0
	}
	s := append([]int64(nil), window...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	rank := int(p*float64(len(s)) + 0.5)
	if rank < 1 {
		rank = 1
	}
	if rank > len(s) {
		rank = len(s)
	}
	return s[rank-1]
}
