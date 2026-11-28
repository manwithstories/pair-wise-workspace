package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"archivecheck/internal/archive"
	"archivecheck/internal/media"
)

// verifyReport is the independent re-check result.
type verifyReport struct {
	out        io.Writer
	segmentsOK int
	segments   int
	framesOK   int
	frames     int
	quarantine int
	digest     string
	recovered  int
	failed     bool
}

func runVerify(args []string, stdout io.Writer) error {
	fs := newFlagSet("verify")
	bundle := fs.String("bundle", "", "bundle directory produced by demo")
	if err := fs.Parse(args); err != nil {
		return usagef("%v", err)
	}
	if fs.NArg() != 0 {
		return usagef("unexpected argument %q", fs.Arg(0))
	}
	if *bundle == "" {
		return usagef("--bundle is required")
	}
	info, err := os.Stat(*bundle)
	if err != nil || !info.IsDir() {
		return media.NewFault(media.FaultUnrecoverableIO, media.StageArchive,
			"bundle %q is not a directory", *bundle).WithSource(*bundle)
	}
	rep := &verifyReport{out: stdout}
	err = rep.verify(*bundle)
	rep.print()
	if err == nil && rep.failed {
		return &acceptanceError{reasons: []string{
			fmt.Sprintf("segment_hash %d/%d", rep.segmentsOK, rep.segments)}}
	}
	return err
}

// verify recomputes every segment digest from disk and, when the index can be
// rebuilt, every frame payload digest. It shares no cached state with demo:
// digests come straight from the files.
func (r *verifyReport) verify(root string) error {
	records, err := archive.ReadIndex(filepath.Join(root, "index", "segments.jsonl"))
	if err != nil {
		return err
	}
	if len(records) == 0 {
		return media.NewFault(media.FaultIndexOutOfRange, media.StageArchive,
			"bundle has no committed segments").WithSource(root)
	}
	r.segments = len(records)
	badSegments := map[string]bool{}
	for _, rec := range records {
		if err := archive.VerifySegment(root, rec); err != nil {
			if f, ok := media.AsFault(err); ok && f.Recoverable {
				fmt.Fprintf(r.out, "segment %s FAILED: %v\n", rec.ID, err)
				r.failed = true
				// A segment whose bytes no longer match must be skipped by
				// enumeration too: its frames cannot be trusted from disk.
				badSegments[rec.ID] = true
				continue
			}
			return err
		}
		r.segmentsOK++
	}
	r.digest = archive.BundleDigest(records)

	notes, err := archive.ReadQuarantine(root)
	if err != nil {
		return err
	}
	r.quarantine = len(notes)

	entries, fallbacks, err := archive.RebuildIndex(root, records, nil)
	if err != nil {
		return err
	}
	r.recovered = fallbacks
	total := 0
	for _, rec := range records {
		if rec.LastIndex+1 > total {
			total = rec.LastIndex + 1
		}
	}
	lk, err := archive.NewLookup(entries, total)
	if err != nil {
		return err
	}
	data, segs, err := archive.LoadSegments(root, records)
	if err != nil {
		return err
	}
	r.frames = total
	for i := 0; i < total; i++ {
		e, ok := lk.Get(i)
		if !ok || badSegments[e.SegmentID] {
			continue
		}
		if _, err := archive.ReadFrameIn(data, segs, lk, i); err == nil {
			r.framesOK++
		} else if !media.IsRecoverable(err) {
			return err
		}
	}
	if r.failed {
		r.framesOK = 0
	}
	return nil
}

func (r *verifyReport) print() {
	pct := func(ok, tot int) string {
		if tot == 0 {
			return "0.00%(0/0)"
		}
		return fmt.Sprintf("%.2f%%(%d/%d)", 100*float64(ok)/float64(tot), ok, tot)
	}
	fmt.Fprintf(r.out, "verify segment_hash=%s\n", pct(r.segmentsOK, r.segments))
	fmt.Fprintf(r.out, "verify frame_digest=%s\n", pct(r.framesOK, r.frames))
	fmt.Fprintf(r.out, "verify quarantined=%d\n", r.quarantine)
	fmt.Fprintf(r.out, "verify digest=%s\n", r.digest)
	if r.failed || r.segmentsOK != r.segments || r.framesOK != r.frames {
		fmt.Fprintf(r.out, "verify result=MISMATCH\n")
		return
	}
	fmt.Fprintf(r.out, "verify result=PASS\n")
}
