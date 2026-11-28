package flow

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"relayforge/internal/timebase"
)

// SegmentTask is one media segment to verify. URI is bundle-relative and Abs
// is its resolved local path; both are reported so faults are actionable.
type SegmentTask struct {
	Rendition string
	Track     string
	Number    int64
	URI       string
	Abs       string
	// Slow simulates a slow downstream/disk for this segment. It is applied
	// inside the consumer so the queue actually backs up.
	Slow time.Duration
}

// VerifyOptions configures the bounded verification pipeline.
type VerifyOptions struct {
	ChunkSize int
	Queue     int
	Consumers int
	Retries   int
	// Loss may inject a transient failure before an attempt. attempt is
	// zero-based; returning non-nil marks that attempt as a packet loss and
	// the task is retried up to Retries times.
	Loss func(task SegmentTask, attempt int) error
}

const (
	// DefaultChunkSize is the fixed streaming block size. Verification never
	// holds more than one block plus one header line of a segment in memory.
	DefaultChunkSize = 512
	// DefaultQueue is the required default queue depth.
	DefaultQueue = 4
	maxHeader    = 512
)

func (o VerifyOptions) normalize() VerifyOptions {
	if o.ChunkSize <= 0 {
		o.ChunkSize = DefaultChunkSize
	}
	if o.Queue <= 0 {
		o.Queue = DefaultQueue
	}
	if o.Consumers <= 0 {
		o.Consumers = 2
	}
	if o.Retries < 0 {
		o.Retries = 0
	}
	return o
}

// Outcome is the final state of one task.
type Outcome struct {
	Task      SegmentTask
	OK        bool
	Attempts  int
	HadLoss   bool
	Recovered bool
	Elapsed   time.Duration
	Digest    string
	Fault     *timebase.Fault
}

// VerifyResult aggregates outcomes and runtime measurements.
type VerifyResult struct {
	Outcomes  []Outcome
	Faults    []*timebase.Fault
	Stats     Stats
	Latencies []time.Duration
	Losses    int
	Recovered int
	Verified  int
	Failed    int
}

// VerifySegments streams every task through a bounded queue of consumers.
// The producer blocks when the queue is full, so a slow consumer pushes back
// on the reader instead of growing memory.
func VerifySegments(tasks []SegmentTask, opts VerifyOptions) (*VerifyResult, error) {
	opts = opts.normalize()
	stream, err := New(opts.Queue)
	if err != nil {
		return nil, err
	}
	outcomes := make([]Outcome, len(tasks))
	var wg sync.WaitGroup
	for c := 0; c < opts.Consumers; c++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				item, err := stream.Dequeue(context.Background())
				if err != nil {
					return
				}
				task, ok := item.Payload.(SegmentTask)
				if !ok {
					continue
				}
				outcomes[item.Seq] = verifyOne(task, opts)
			}
		}()
	}
	go func() {
		for i, task := range tasks {
			if err := stream.Enqueue(context.Background(), Item{Seq: int64(i), Kind: "segment", Payload: task}); err != nil {
				break
			}
		}
		stream.Close()
	}()
	wg.Wait()
	stats := stream.Stats()
	res := &VerifyResult{Outcomes: outcomes, Stats: stats}
	for _, o := range outcomes {
		res.Latencies = append(res.Latencies, o.Elapsed)
		if o.HadLoss {
			res.Losses++
		}
		if o.Recovered {
			res.Recovered++
		}
		if o.OK {
			res.Verified++
		} else {
			res.Failed++
			if o.Fault != nil {
				res.Faults = append(res.Faults, o.Fault)
			}
		}
	}
	return res, nil
}

func verifyOne(task SegmentTask, opts VerifyOptions) Outcome {
	start := time.Now()
	out := Outcome{Task: task}
	var lastErr error
	for attempt := 0; attempt <= opts.Retries; attempt++ {
		out.Attempts = attempt + 1
		if task.Slow > 0 {
			time.Sleep(task.Slow)
		}
		if opts.Loss != nil {
			if err := opts.Loss(task, attempt); err != nil {
				out.HadLoss = true
				lastErr = timebase.Wrap(err, timebase.StageFlow, "segment-loss",
					"transient loss reading %s (attempt %d/%d)",
					task.URI, attempt+1, opts.Retries+1)
				continue
			}
		}
		digest, err := VerifyFile(task.Abs, opts.ChunkSize)
		if err == nil {
			out.OK = true
			out.Digest = digest
			out.Recovered = out.HadLoss
			out.Elapsed = time.Since(start)
			return out
		}
		lastErr = err
		// Integrity failures are material, not transient: retrying cannot
		// repair truncated or mismatched bytes.
		break
	}
	if f, ok := lastErr.(*timebase.Fault); ok {
		out.Fault = f.WithLocation(task.Track, task.Rendition, task.Number)
	} else {
		out.Fault = timebase.Wrap(lastErr, timebase.StageFlow, "segment-verify",
			"verify %s", task.URI).WithLocation(task.Track, task.Rendition, task.Number)
	}
	if out.HadLoss && !out.OK {
		// Exhausted retries: make it explicit that this is a material defect.
		out.Fault.Code = "segment-unrecovered"
	}
	out.Elapsed = time.Since(start)
	return out
}

// VerifyFile streams a segment through a fixed-size buffer and checks the
// self-describing header against the payload. Nothing beyond one chunk plus
// the header line is held in memory.
func VerifyFile(abs string, chunkSize int) (string, error) {
	if chunkSize <= 0 {
		chunkSize = DefaultChunkSize
	}
	f, err := os.Open(abs)
	if err != nil {
		code := "segment-unreadable"
		if os.IsNotExist(err) {
			code = "segment-missing"
		}
		return "", timebase.Wrap(err, timebase.StageFlow, code, "open %s", abs)
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, maxHeader)
	header, err := br.ReadString('\n')
	if err != nil {
		return "", timebase.New(timebase.StageFlow, "segment-header", "%s: unreadable header", abs)
	}
	if len(header) > maxHeader {
		return "", timebase.New(timebase.StageFlow, "segment-header", "%s: header exceeds %d bytes", abs, maxHeader)
	}
	fields, err := parseHeader(strings.TrimRight(header, "\r\n"))
	if err != nil {
		return "", timebase.Wrap(err, timebase.StageFlow, "segment-header", "%s", abs)
	}
	h := sha256.New()
	buf := make([]byte, chunkSize)
	n, err := io.CopyBuffer(h, io.LimitReader(br, fields.size), buf)
	if err != nil {
		return "", timebase.Wrap(err, timebase.StageFlow, "segment-read", "%s: read payload", abs)
	}
	if n != fields.size {
		return "", timebase.New(timebase.StageFlow, "segment-truncated",
			"%s: read %d of %d payload bytes", abs, n, fields.size)
	}
	if _, err := br.ReadByte(); err != io.EOF {
		return "", timebase.New(timebase.StageFlow, "segment-length",
			"%s: trailing bytes after declared %d-byte payload", abs, fields.size)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != fields.sha {
		return "", timebase.New(timebase.StageFlow, "segment-corrupt",
			"%s: payload sha256 %s, declared %s", abs, got, fields.sha)
	}
	return got, nil
}

type segHeader struct {
	size int64
	sha  string
}

func parseHeader(line string) (segHeader, error) {
	parts := strings.Fields(line)
	if len(parts) != 4 || parts[0] != "RFSEG1" {
		return segHeader{}, timebase.New(timebase.StageFlow, "segment-header",
			"expected RFSEG1 num=<n> bytes=<n> sha256=<hex>, got %q", line)
	}
	var out segHeader
	for _, p := range parts[1:] {
		k, v, ok := strings.Cut(p, "=")
		if !ok {
			return out, timebase.New(timebase.StageFlow, "segment-header", "bad field %q", p)
		}
		switch k {
		case "num":
			if _, err := strconv.ParseInt(v, 10, 64); err != nil {
				return out, timebase.New(timebase.StageFlow, "segment-header", "bad num %q", v)
			}
		case "bytes":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 {
				return out, timebase.New(timebase.StageFlow, "segment-header", "bad bytes %q", v)
			}
			out.size = n
		case "sha256":
			if len(v) != 64 {
				return out, timebase.New(timebase.StageFlow, "segment-header", "bad sha256 length %d", len(v))
			}
			out.sha = v
		default:
			return out, timebase.New(timebase.StageFlow, "segment-header", "unknown field %q", k)
		}
	}
	if out.sha == "" {
		return out, timebase.New(timebase.StageFlow, "segment-header", "missing sha256")
	}
	return out, nil
}

// ChunkHeader renders a segment header for fixtures and tests.
func ChunkHeader(num int64, payload []byte) string {
	sum := sha256.Sum256(payload)
	return fmt.Sprintf("RFSEG1 num=%d bytes=%d sha256=%s\n", num, len(payload), hex.EncodeToString(sum[:]))
}
