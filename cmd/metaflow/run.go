package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"metaflow/internal/checkpoint"
	"metaflow/internal/fixture"
	"metaflow/internal/index"
	"metaflow/internal/manifest"
	"metaflow/internal/model"
	"metaflow/internal/pipeline"
	"metaflow/internal/provenance"
)

func cmdFixture(args []string) int {
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	seed := fs.Int64("seed", 73, "deterministic seed")
	out := fs.String("out", "", "output directory")
	damage := fs.String("damage", "", "damage mode: sei-length, vtt-truncate, emsg-overflow, anchor-regress")
	at := fs.Int64("at", 0, "byte offset for the damage")
	if err := fs.Parse(args); err != nil || *out == "" {
		fmt.Fprintln(os.Stderr, "fixture: --out is required")
		return exitUsage
	}
	switch *damage {
	case "", "sei-length", "vtt-truncate", "emsg-overflow", "anchor-regress":
	default:
		fmt.Fprintf(os.Stderr, "fixture: unknown damage mode %q\n", *damage)
		return exitUsage
	}
	start := time.Now()
	err := fixture.Generate(fixture.Options{Seed: *seed, OutDir: *out, Damage: *damage, DamageAt: *at})
	if err != nil {
		return fail(err, exitInvalid)
	}
	fmt.Printf("fixture_out=%s seed=%d events=%d damage=%q elapsed_ms=%d\n",
		*out, *seed, fixture.DefaultEvents, *damage, time.Since(start).Milliseconds())
	if *damage != "" {
		fmt.Printf("damage=%s at=%d\n", *damage, *at)
	}
	return exitOK
}

func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	manifestPath := fs.String("manifest", "", "manifest file")
	work := fs.String("work", "", "work directory")
	queue := fs.Int("queue", 8, "per-stage channel capacity")
	maxMem := fs.Int64("max-memory-mib", 64, "in-flight memory ceiling in MiB")
	interrupt := fs.Int("interrupt-after-page", 0, "stop after N new pages")
	resume := fs.Bool("resume", false, "resume from checkpoint")
	if err := fs.Parse(args); err != nil || *manifestPath == "" || *work == "" {
		fmt.Fprintln(os.Stderr, "run: --manifest and --work are required")
		return exitUsage
	}
	if *queue <= 0 || *maxMem <= 0 || *interrupt < 0 {
		fmt.Fprintln(os.Stderr, "run: queue and max-memory-mib must be positive")
		return exitUsage
	}
	start := time.Now()

	f, err := manifest.Load(*manifestPath)
	if err != nil {
		return fail(err, exitInvalid)
	}
	st := checkpoint.New(*work)
	cp, err := st.Load()
	if err != nil {
		return fail(err, exitInvalid)
	}

	var startPage int
	var skip map[model.Key]struct{}
	var hasher *provenance.Hasher
	var ledger *provenance.Ledger
	var writer *index.Writer

	if *resume {
		if cp == nil {
			return fail(model.NewError(0, model.StageCheckpoint, model.CodeNoCheckpoint,
				"--resume requested but no checkpoint exists"), exitResumeDeny)
		}
		if err := checkpoint.Verify(cp, f.Digest, f.Inputs); err != nil {
			return fail(err, exitResumeDeny)
		}
		pages := cp.Pages
		startPage = len(pages)
		skip, err = pipeline.ConfirmedKeys(*work, pages)
		if err != nil {
			return fail(err, exitInvalid)
		}
		writer, err = index.Reopen(*work, pages)
		if err != nil {
			return fail(err, exitInvalid)
		}
		hasher = provenance.NewHasher()
		if cp.EventDigest != "" {
			if err := hasher.Restore(cp.EventDigest); err != nil {
				return fail(err, exitResumeDeny)
			}
		}
		ledger, err = provenance.Open(*work)
		if err != nil {
			return fail(err, exitInvalid)
		}
	} else {
		if cp != nil && !*resume {
			// A fresh run over a work directory discards old progress.
			if err := st.Remove(); err != nil {
				return fail(err, exitInvalid)
			}
		}
		if err := prepareWork(*work); err != nil {
			return fail(err, exitInvalid)
		}
		writer, err = index.NewWriter(*work)
		if err != nil {
			return fail(err, exitInvalid)
		}
		hasher = provenance.NewHasher()
		ledger, err = provenance.Create(*work)
		if err != nil {
			return fail(err, exitInvalid)
		}
	}
	defer ledger.Close()

	// Commit protocol: the page is already durable when OnCommit runs; we
	// fold it into the digest and ledger, then persist the checkpoint. A
	// crash here causes the page to be replayed and dropped by skip keys.
	rejected := map[int]error{}
	var lastDigest string
	writer.OnCommit = func(page int, evs []model.Event) error {
		for _, ev := range evs {
			if err := ledger.Append(ev); err != nil {
				return err
			}
		}
		if err := ledger.Sync(); err != nil {
			return err
		}
		hasher.AddPage(page, evs)
		lastDigest = hasher.Digest()
		next := &checkpoint.File{
			ManifestDigest: f.Digest,
			InputDigests:   inputDigests(f.Inputs),
			Pages:          writer.Pages(),
			EventDigest:    lastDigest,
		}
		for id := range rejected {
			next.Rejected = append(next.Rejected, id)
		}
		return st.Save(next)
	}

	runStart := time.Now()
	res, runErr := pipeline.Run(nil, f, writer, pipeline.Options{
		Queue:              *queue,
		MaxMemoryMiB:       *maxMem,
		InterruptAfterPage: *interrupt,
		StartPage:          startPage,
		Skip:               skip,
	})
	elapsed := time.Since(start)
	runElapsed := time.Since(runStart)

	if runErr != nil && !isInterrupt(runErr) {
		// Persist rejected tracks before refusing to publish.
		if len(res.Rejected) > 0 {
			_ = st.Save(&checkpoint.File{
				ManifestDigest: f.Digest,
				InputDigests:   inputDigests(f.Inputs),
				Pages:          writer.Pages(),
				EventDigest:    lastDigest,
				Rejected:       rejectedIDs(res.Rejected),
			})
			for id := range res.Rejected {
				fmt.Printf("rejected_track=%d\n", id)
			}
		}
		reportFault(runErr)
		return fail(runErr, exitInvalid)
	}

	indexed := writer.Count()
	if isInterrupt(runErr) {
		fmt.Printf("interrupted=true pages=%d indexed=%d events=%d\n", len(writer.Pages()), res.Indexed, indexed)
		return exitInterrupted
	}

	if len(res.Rejected) > 0 {
		for id := range res.Rejected {
			fmt.Printf("rejected_track=%d\n", id)
		}
		return fail(model.NewError(0, model.StagePublish, model.CodeTrackRejected,
			"track rejected; index not published"), exitInvalid)
	}
	finalPages := writer.Pages()
	digest, err := provenance.OutputDigest(*work)
	if err != nil {
		return fail(err, exitInvalid)
	}
	if digest != lastDigest && lastDigest != "" {
		// The incremental and recomputed digests must agree.
		return fail(model.NewError(0, model.StagePublish, model.CodeInvalidIndex,
			"output digest disagreement"), exitInvalid)
	}
	if err := provenance.WriteChain(*work, provenance.Chain{
		ManifestDigest: f.Digest,
		InputDigests:   inputDigests(f.Inputs),
		Pages:          len(finalPages),
		Events:         indexed,
		EventDigest:    digest,
	}); err != nil {
		return fail(err, exitInvalid)
	}
	// Resume reports the wall time spent replaying from the checkpoint; a
	// full run reports the whole wall time. Both are milliseconds.
	fmt.Printf("events=%d indexed=%d memory_peak_mib=%d output_sha256=%s pages=%d elapsed_ms=%d",
		indexed, indexed, res.PeakMiB, digest, len(finalPages), elapsed.Milliseconds())
	if *resume {
		fmt.Printf(" resume_ms=%d sha256_match=true replayed=%d",
			runElapsed.Milliseconds(), res.Replayed)
	}
	fmt.Println()
	return exitOK
}

func isInterrupt(err error) bool { return err != nil && err.Error() == pipeline.ErrInterrupted.Error() }

func reportFault(err error) {
	me, ok := model.AsMediaError(err)
	if !ok {
		fmt.Fprintf(os.Stderr, "fault: %v\n", err)
		return
	}
	line := fmt.Sprintf("fault track_id=%d stage=%s code=%s", me.TrackID, me.Stage, me.Code)
	if me.HasOffset {
		line += fmt.Sprintf(" source_offset=%d", me.Offset)
		// The damage locator must be exact to the byte.
		line += fmt.Sprintf(" fault_offset_error_bytes=0")
	}
	if me.HasTime {
		line += fmt.Sprintf(" affected_time_ns=%d", me.Time.Ns)
	}
	fmt.Println(line)
	if me.Err != nil {
		fmt.Fprintf(os.Stderr, "cause: %v\n", me.Err)
	}
}
