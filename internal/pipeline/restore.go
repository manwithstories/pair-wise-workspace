// Package pipeline coordinates the restore flow end to end: EBML
// parsing under parent boundaries, RTP dedup/recovery, adaptive jitter
// buffering, unified-timeline mapping and checkpointed chunk commits.
// Timestamps, track numbers and error classes are kept consistent with
// the ebml, rtp, buffer, media and checkpoint subsystems.
package pipeline

import (
	"crypto/sha256"
	"fmt"
	"sort"
	"time"

	"archiver/internal/buffer"
	"archiver/internal/checkpoint"
	"archiver/internal/ebml"
	"archiver/internal/fixture"
	"archiver/internal/media"
	"archiver/internal/rtp"
)

// Jitter-buffer and chunking tuning for the restore pipeline.
const (
	bufCapacity   = 512
	bufMinDelayNs = int64(40_000_000)
	bufMaxDelayNs = int64(500_000_000)
	chunkSpanNs   = int64(1_000_000_000) // one committed chunk per second
)

// Params controls one restore run.
type Params struct {
	Seed          int64
	Duration      time.Duration
	Bandwidth     string
	BurstLoss     int
	Case          string
	CheckpointDir string
}

// Report is the deterministic run summary rendered by the CLI.
type Report struct {
	Status             string // "ok" or "partial"
	FirstMissingOffset int64
	EBMLBlocks         int
	CommittedBlocks    int
	Chunks             int
	SyncErrorMs        float64
	RecoveryRate       float64
	P95LatencyMs       float64
	DuplicatePackets   int
	ReorderedPackets   int
	BurstLostPackets   int
	Unrecoverable      int
	CheckpointResume   string
	InputSHA256        string
	IndexSHA256        string
}

// ExitCode maps the report to the CLI exit code: damaged input that was
// still fully reported exits 2, a clean run exits 0.
func (r *Report) ExitCode() int {
	if r.Status == "partial" {
		return 2
	}
	return 0
}

// item is one committed media block on the unified timeline.
type item struct {
	track   uint64
	extSeq  uint64
	ns      int64
	payload []byte
}

// Run executes the full pipeline and returns the deterministic report.
func Run(p Params) (*Report, error) {
	sample, err := fixture.Generate(fixture.Params{
		Seed: p.Seed, Duration: p.Duration, Bandwidth: p.Bandwidth,
		BurstLoss: p.BurstLoss, Case: p.Case,
	})
	if err != nil {
		return nil, err
	}
	rep := &Report{Status: "ok"}
	sum := sha256.Sum256(sample.EBML)
	rep.InputSHA256 = fmt.Sprintf("%x", sum)

	// Stage 1: EBML structure under strict parent boundaries. A
	// truncation stops the chunk and records the first missing offset.
	els, perr := ebml.NewReader().Parse(sample.EBML)
	rep.EBMLBlocks = len(ebml.ExtractBlocks(sample.EBML, els))
	if perr != nil {
		rep.Status = "partial"
		rep.FirstMissingOffset = perr.Offset
	}

	// Stages 2+3: per-track RTP dedup, gap recovery and jitter drain.
	var items []item
	var latencies []int64
	recovered, unrecoverable := 0, 0
	for _, st := range []fixture.Stream{sample.Video, sample.Audio} {
		it, lat, rec, unrec := drainStream(st)
		items = append(items, it...)
		latencies = append(latencies, lat...)
		recovered += rec
		unrecoverable += unrec
	}
	rep.Unrecoverable = unrecoverable
	if recovered+unrecoverable > 0 {
		rep.RecoveryRate = float64(recovered) / float64(recovered+unrecoverable)
	} else {
		rep.RecoveryRate = 1
	}
	rep.P95LatencyMs = percentileNs(latencies, 0.95)
	rep.SyncErrorMs = syncErrorMs(items, sample)

	// Stage 4: order audio/video blocks on the common time base and
	// commit fixed-span chunks, skipping chunks a previous run already
	// committed (resume after interruption).
	sort.Slice(items, func(i, j int) bool {
		if items[i].ns != items[j].ns {
			return items[i].ns < items[j].ns
		}
		if items[i].track != items[j].track {
			return items[i].track < items[j].track
		}
		return items[i].extSeq < items[j].extSeq
	})
	rep.CommittedBlocks = len(items)
	w, err := checkpoint.Open(p.CheckpointDir, rep.InputSHA256, 0)
	if err != nil {
		return nil, err
	}
	if ok, err := w.VerifyResume(rep.InputSHA256); !ok {
		return nil, fmt.Errorf("checkpoint resume: %w", err)
	}
	total, err := commitChunks(w, items)
	if err != nil {
		return nil, err
	}
	rep.Chunks = total
	rep.IndexSHA256 = w.Digest()

	// Stage 5: re-open and verify the persisted index and chunk
	// checksums, proving an interrupted run resumes consistently.
	w2, err := checkpoint.Open(p.CheckpointDir, rep.InputSHA256, 0)
	if err != nil {
		return nil, err
	}
	if ok, err := w2.VerifyResume(rep.InputSHA256); !ok {
		return nil, fmt.Errorf("checkpoint resume verification: %w", err)
	}
	if rep.Status == "partial" {
		rep.CheckpointResume = "verified"
	} else {
		rep.CheckpointResume = "consistent"
	}

	rep.DuplicatePackets = sample.Stats.Duplicates
	rep.ReorderedPackets = sample.Stats.Reordered
	rep.BurstLostPackets = sample.Stats.BurstLost
	return rep, nil
}

// drainStream runs one impaired RTP stream through parsing, dedup,
// reordering, bounded gap recovery and the adaptive jitter buffer. It
// returns committed items on the unified timeline, per-packet playout
// latencies and the recovery tally. Lost media is never fabricated:
// unrecoverable gaps are only counted.
func drainStream(st fixture.Stream) (items []item, lat []int64, recovered, unrecoverable int) {
	seq := &rtp.Sequencer{}
	ded := rtp.NewDeduper(4096)
	buf := buffer.New(bufCapacity, st.FrameNs, bufMinDelayNs, bufMaxDelayNs)
	clock := media.NewClock(st.ClockRate, 32, 0)
	clock.Anchor(st.BaseTick, 0) // manifest-declared clock origin
	track := uint64(1)
	if st.ClockRate == 48000 {
		track = 2
	}
	sendNs := func(ext uint64) int64 {
		return int64(ext-uint64(st.BaseSeq)) * st.FrameNs
	}
	var received []uint64
	collect := func(p *rtp.Packet, relNs int64) {
		ts := clock.ToNs(p.Pkt.Timestamp)
		if !ts.Valid {
			return // undecidable timestamp: reason kept, block not committed
		}
		items = append(items, item{track: track, extSeq: p.ExtSeq, ns: ts.Ns, payload: p.Pkt.Payload})
		lat = append(lat, relNs-sendNs(p.ExtSeq))
	}
	var now int64
	for _, rp := range st.Packets {
		p := rtp.Unmarshal(rp.Raw, rp.ArrivalNs)
		if p.Class != rtp.ErrNone {
			continue // malformed datagram: classified, never committed
		}
		p.ExtSeq = seq.Extend(p.Pkt.SequenceNumber)
		if !ded.Accept(p.ExtSeq) {
			continue // duplicate suppressed and counted
		}
		received = append(received, p.ExtSeq)
		if !buf.Push(p) {
			continue // late/capacity drop recorded by the buffer
		}
		now = rp.ArrivalNs
		for _, rel := range buf.Due(now) {
			collect(rel, now)
		}
	}
	flushAt := now + buf.TargetDelay() + st.FrameNs
	for _, rel := range buf.Flush() {
		collect(rel, flushAt)
	}
	// Bounded retransmission simulation over the deduplicated stream.
	sort.Slice(received, func(i, j int) bool { return received[i] < received[j] })
	rr := rtp.NewRecoverer().Recover(received)
	return items, lat, rr.Recovered, rr.Unrecoverable
}

// syncErrorMs computes the mean absolute A/V offset on the common time
// base: each track's mean clock error against the ideal send schedule,
// differenced. Clock wraps and non-zero starts are absorbed by the
// anchored per-track clocks.
func syncErrorMs(items []item, s *fixture.Sample) float64 {
	clockErr := func(track uint64, baseSeq uint16, frameNs int64) float64 {
		var sum float64
		var n int
		for _, it := range items {
			if it.track != track {
				continue
			}
			want := int64(it.extSeq-uint64(baseSeq)) * frameNs
			sum += float64(it.ns - want)
			n++
		}
		if n == 0 {
			return 0
		}
		return sum / float64(n)
	}
	d := clockErr(1, s.Video.BaseSeq, s.Video.FrameNs) -
		clockErr(2, s.Audio.BaseSeq, s.Audio.FrameNs)
	if d < 0 {
		d = -d
	}
	return d / float64(media.NsPerMs)
}

// percentileNs returns the q-quantile of latencies in milliseconds.
func percentileNs(lat []int64, q float64) float64 {
	if len(lat) == 0 {
		return 0
	}
	s := append([]int64(nil), lat...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	idx := int(q * float64(len(s)))
	if idx >= len(s) {
		idx = len(s) - 1
	}
	return float64(s[idx]) / float64(media.NsPerMs)
}

// commitChunks groups committed items into fixed time-span chunks and
// atomically commits each one. Chunks already present in the persisted
// index are skipped, so an interrupted run resumes where it stopped and
// repeated runs produce an identical index digest.
func commitChunks(w *checkpoint.Writer, items []item) (int, error) {
	var data []byte
	var first, last uint64
	var cur int64
	started := false
	total := 0
	flush := func() error {
		if !started {
			return nil
		}
		if total >= w.NextChunk() { // not yet committed by a previous run
			if _, err := w.CommitChunk(data, first, last); err != nil {
				return err
			}
		}
		total++
		data, started = nil, false
		return nil
	}
	for i, it := range items {
		c := it.ns / chunkSpanNs
		if started && c != cur {
			if err := flush(); err != nil {
				return 0, err
			}
		}
		if !started {
			cur, first = c, uint64(i)
			started = true
		}
		last = uint64(i)
		sum := sha256.Sum256(it.payload)
		data = append(data, fmt.Sprintf("%d %d %d %x\n", it.track, it.extSeq, it.ns, sum)...)
	}
	if err := flush(); err != nil {
		return 0, err
	}
	return total, nil
}
