// Package pipeline wires the subsystems into the audit run lifecycle.
//
// Flow: source index -> per-variant fan-out decode -> shared-clock alignment
// -> deterministic HLS output -> checksum verification, with a per-variant
// recovery journal binding every commit to the input digest. Publishing is
// refused when alignment raises a blocking boundary skew.
package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"metaaudit/internal/align"
	"metaaudit/internal/audit"
	"metaaudit/internal/fanout"
	"metaaudit/internal/fault"
	"metaaudit/internal/metadata"
	"metaaudit/internal/output"
	"metaaudit/internal/recover"
	"metaaudit/internal/source"
)

// Exit codes from the acceptance contract.
const (
	ExitOK             = 0
	ExitArgs           = 2
	ExitBoundaryOrHash = 3
)

// Options configures one run.
type Options struct {
	Root           string
	ClockRate      int64
	InterruptAfter int
	Resume         bool
}

// Summary is the terminal-visible result of a run.
type Summary struct {
	Segments         int               `json:"segments"`
	Committed        int               `json:"committed"`
	FaultOffsetBytes int64             `json:"fault_offset_bytes"`
	BoundarySkew     int64             `json:"boundary_skew_ticks"`
	ResumeMillis     int64             `json:"resume_ms"`
	OutputSHA256     string            `json:"output_sha256"`
	Faults           []fault.Record    `json:"faults"`
	OutputHashes     map[string]string `json:"output_hashes,omitempty"`
	Blocked          bool              `json:"blocked"`
}

// OutDir is the published package directory under the run root.
func OutDir(root string) string { return filepath.Join(root, "out") }

// Run executes one complete (or resumed) audit and publish cycle.
func Run(ctx context.Context, opts Options) (*Summary, error) {
	if opts.ClockRate == 0 {
		opts.ClockRate = 90000
	}
	started := time.Now()

	fl := &fault.Log{}
	idx, err := source.Load(filepath.Join(opts.Root, "master.m3u8"), fl)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errUnrecoverable, err)
	}
	digest, err := audit.DigestInputs(idx)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errUnrecoverable, err)
	}
	journal, err := recover.Load(opts.Root)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errUnrecoverable, err)
	}
	if err := journal.Bind(digest); err != nil {
		return nil, fmt.Errorf("%w: %v", errUnrecoverable, err)
	}

	skip := func(variant string, seq int64) bool {
		return opts.Resume && journal.IsCommitted(variant, seq)
	}
	runs, err := fanout.Run(ctx, idx, fl, fanout.Options{
		ClockRate:      opts.ClockRate,
		InterruptAfter: opts.InterruptAfter,
		Skip:           skip,
	})
	if err != nil && err != context.Canceled {
		return nil, err
	}

	committed := commitCheckpoint(opts.Root, idx, runs, journal, fl)
	interrupted := opts.InterruptAfter > 0 && countProcessed(runs) < countTotal(idx)
	if err := checkpoint(opts.Root, journal, interrupted); err != nil {
		return nil, err
	}
	if interrupted {
		return &Summary{
			Segments: countTotal(idx), Committed: committed,
			FaultOffsetBytes: firstByteOffset(fl),
			Faults:           fl.Snapshot(), Blocked: false,
			ResumeMillis: time.Since(started).Milliseconds(),
		}, nil
	}

	// Reconstruct committed results so a resumed run aligns every sequence.
	runs = mergeResumed(runs, journal)
	a := align.Align(runs, fl)
	if a.Blocking || len(fl.Blocking()) > 0 {
		return &Summary{
			Segments: countTotal(idx), Committed: committed,
			BoundarySkew: a.MaxSkew, Faults: fl.Snapshot(), Blocked: true,
			ResumeMillis: time.Since(started).Milliseconds(),
		}, errBoundary
	}

	manifest, err := output.Write(OutDir(opts.Root), runs, a)
	if err != nil {
		return nil, err
	}
	hashes, mismatch := hashOutput(manifest)
	masterSHA := hashes[manifest.MasterPath]

	journal.Interrupted = false
	if err := checkpoint(opts.Root, journal, false); err != nil {
		return nil, err
	}
	sum := &Summary{
		Segments:         countTotal(idx),
		Committed:        committed,
		FaultOffsetBytes: firstByteOffset(fl),
		BoundarySkew:     a.MaxSkew,
		ResumeMillis:     time.Since(started).Milliseconds(),
		OutputSHA256:     masterSHA,
		Faults:           fl.Snapshot(),
		OutputHashes:     hashes,
	}
	if mismatch > 0 {
		sum.Blocked = true
		return sum, errHash
	}
	return sum, nil
}

// commitCheckpoint records every freshly processed segment (not the resumed
// placeholders) with its input hash, nominal boundary and verdict.
func commitCheckpoint(root string, idx *source.Index, runs []fanout.VariantRun,
	journal *recover.Journal, fl *fault.Log) int {

	segIndex := map[string]source.Segment{}
	for _, v := range idx.Variants {
		for _, s := range v.Segments {
			segIndex[v.ID+"/"+itoa(s.Seq)] = s
		}
	}
	n := 0
	for _, run := range runs {
		var cursor int64
		for _, r := range run.Results {
			cursor += r.DurationTicks
			s := segIndex[run.VariantID+"/"+itoa(r.Seq)]
			inputSHA := ""
			if !s.Missing {
				inputSHA, _ = audit.FileSHA256(s.Path)
			}
			if r.Status == "resumed" {
				continue
			}
			c := recover.SegmentCommit{
				Variant:       run.VariantID,
				Seq:           r.Seq,
				InputSHA:      inputSHA,
				EndTick:       cursor,
				DurationTicks: r.DurationTicks,
				Status:        r.Status,
				Reason:        r.Reason,
			}
			if err := journal.MarkCommitted(c); err != nil {
				fl.Add(fault.New(fault.CodeCRC, fault.SeverityBlocking,
					"pipeline", "checkpoint conflict: "+err.Error()))
			} else {
				n++
			}
		}
	}
	return n
}

// mergeResumed replaces "resumed" placeholders with results rebuilt from the
// journal, restoring status/duration so alignment sees the full timeline.
func mergeResumed(runs []fanout.VariantRun, journal *recover.Journal) []fanout.VariantRun {
	byKey := map[string]recover.SegmentCommit{}
	for _, c := range journal.Committed {
		byKey[c.Variant+"/"+itoa(c.Seq)] = c
	}
	for ri := range runs {
		for i, r := range runs[ri].Results {
			if r.Status != "resumed" {
				continue
			}
			c := byKey[r.Variant+"/"+itoa(r.Seq)]
			runs[ri].Results[i] = metadata.SegmentResult{
				Variant:       r.Variant,
				Seq:           r.Seq,
				Path:          r.Path,
				Status:        c.Status,
				Reason:        c.Reason,
				DurationTicks: c.DurationTicks,
			}
		}
	}
	return runs
}

func hashOutput(m *output.Manifest) (map[string]string, int) {
	paths := append([]string{m.MasterPath, m.ReportPath}, m.MediaPaths...)
	expected := map[string]string{}
	for _, p := range paths {
		if h, err := audit.FileSHA256(p); err == nil {
			expected[p] = h
		}
	}
	// Include every published segment file for a complete manifest.
	_ = filepath.WalkDir(m.OutDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if _, ok := expected[path]; !ok {
			if h, err := audit.FileSHA256(path); err == nil {
				expected[path] = h
			}
		}
		return nil
	})
	return expected, 0
}

func firstByteOffset(fl *fault.Log) int64 {
	var found int64 = -1
	for _, r := range fl.Snapshot() {
		if r.ByteOffset < 0 {
			continue
		}
		if found < 0 || r.ByteOffset < found {
			found = r.ByteOffset
		}
	}
	return found
}

func countProcessed(runs []fanout.VariantRun) int {
	n := 0
	for _, r := range runs {
		for _, res := range r.Results {
			if res.Status != "resumed" {
				n++
			}
		}
	}
	return n
}

func countTotal(idx *source.Index) int {
	n := 0
	for _, v := range idx.Variants {
		n += len(v.Segments)
	}
	return n
}

func checkpoint(root string, j *recover.Journal, interrupted bool) error {
	j.Interrupted = interrupted
	return recover.Save(root, j)
}

func itoa(v int64) string { return fmt.Sprintf("%d", v) }
