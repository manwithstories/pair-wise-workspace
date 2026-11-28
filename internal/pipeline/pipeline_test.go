package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"relay/internal/clock"
	"relay/internal/render"
	"relay/internal/sample"
	"relay/internal/store"
	"relay/internal/timeline"
)

func layers() []timeline.LayerSpec {
	return []timeline.LayerSpec{
		{Track: "main", Z: 0, Width: 64, Height: 36, Opacity: 255, HoldMS: 100000},
		{Track: "logo", Z: 1, X: 2, Y: 2, Width: 8, Height: 5, Opacity: 200, HoldMS: 100000},
	}
}

func ingest(t *testing.T, e *Engine, cfg sample.Config) {
	t.Helper()
	// Map the generated tracks onto the layer names used by layers():
	// track 0 -> main, track 1 -> logo.
	trackName := map[int64]string{0: "main", 1: "logo"}
	for tr := int64(0); tr < int64(cfg.Tracks); tr++ {
		name, ok := trackName[tr]
		if !ok {
			name = sample.TrackName(int(tr))
		}
		for s := int64(0); s < cfg.Frames; s++ {
			a := sample.GenerateFrame(cfg, tr, s, sample.FaultNone)
			a.Rec.Track = name
			in := FrameInput{
				Ref:    a.Rec.Ref(),
				PTS:    a.Rec.PTS,
				Rate:   a.Rec.Timebase,
				Digest: a.Rec.SHA256,
				PNG:    a.PNG,
			}
			if err := e.Observe(in); err != nil {
				t.Fatalf("observe tr=%d seq=%d: %v", tr, s, err)
			}
		}
	}
}

func baseConfig(work string, total int64) Config {
	return Config{
		WorkDir: work, CanvasW: 64, CanvasH: 36,
		OutRate: clock.Rate{Num: 25, Den: 1}, Layers: layers(), Total: total,
	}
}

func TestResumeEqualsFullRerun(t *testing.T) {
	cfg := sample.DefaultConfig(41, 2, 24)
	const total = int64(24)

	// Reference: uninterrupted full run in work A.
	workA := t.TempDir()
	refEng, err := NewEngine(baseConfig(workA, total))
	if err != nil {
		t.Fatal(err)
	}
	ingest(t, refEng, cfg)
	done, err := refEng.Run()
	if err != nil || !done {
		t.Fatalf("reference run: done=%v err=%v", done, err)
	}
	baseline := refEng.Checkpoint().Results()

	// Interrupted run in work B, stopping before frame 12, then resume.
	workB := t.TempDir()
	eng1, _ := NewEngine(func() Config {
		c := baseConfig(workB, total)
		c.Interrupt = func(idx int64) bool { return idx == 12 }
		return c
	}())
	ingest(t, eng1, cfg)
	done, err = eng1.Run()
	if done || err != ErrInterrupted {
		t.Fatalf("want interrupt, got done=%v err=%v", done, err)
	}
	if eng1.Checkpoint().LastComplete() != 11 {
		t.Fatalf("last complete = %d want 11", eng1.Checkpoint().LastComplete())
	}

	// Resume in a brand-new engine over the same work dir.
	eng2, _ := NewEngine(baseConfig(workB, total))
	ingest(t, eng2, cfg)
	done, err = eng2.Run()
	if err != nil || !done {
		t.Fatalf("resume run: done=%v err=%v", done, err)
	}
	resumed := eng2.Checkpoint().Results()
	if len(resumed) != int(total) {
		t.Fatalf("resumed count=%d want %d", len(resumed), total)
	}
	for i := range baseline {
		if baseline[i].OutputSHA != resumed[i].OutputSHA {
			t.Fatalf("frame %d differs: %s != %s", i, baseline[i].OutputSHA, resumed[i].OutputSHA)
		}
	}
	rep := eng2.BuildReport(12, baseline)
	if !rep.RerunEqual || rep.Duplicates != 0 || rep.ResumeFrames != total-12 {
		t.Fatalf("report wrong: %+v", rep)
	}
}

func TestDuplicateCommitRejectedAcrossRetry(t *testing.T) {
	cfg := sample.DefaultConfig(1, 2, 6)
	work := t.TempDir()
	eng, _ := NewEngine(baseConfig(work, 6))
	ingest(t, eng, cfg)
	if _, err := eng.Run(); err != nil {
		t.Fatal(err)
	}
	// Re-running over the same checkpoint must not append anything: every
	// frame index is already complete, so the loop is empty.
	eng2, _ := NewEngine(baseConfig(work, 6))
	ingest(t, eng2, cfg)
	done, err := eng2.Run()
	if err != nil || !done {
		t.Fatalf("idempotent rerun: %v %v", done, err)
	}
	if len(eng2.Checkpoint().Results()) != 6 {
		t.Fatal("retry created duplicate records")
	}
}

func TestHoldWindowBoundary(t *testing.T) {
	// One track with a frame only at seq 0 (0ms); output at idx 3 = 120ms.
	// Hold 120ms inclusive -> frame 3 succeeds; frame 4 (160ms) must fail.
	work := t.TempDir()
	ly := []timeline.LayerSpec{{Track: "main", Z: 0, Width: 16, Height: 16, Opacity: 255, HoldMS: 120}}
	cfg := Config{WorkDir: work, CanvasW: 16, CanvasH: 16,
		OutRate: clock.Rate{Num: 25, Den: 1}, Layers: ly, Total: 5}
	eng, err := NewEngine(cfg)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.Set(0, 0, color.RGBA{A: 255})
	png, _ := render.Encode(img)
	sum := sha256.Sum256(png)
	if err := eng.Observe(FrameInput{
		Ref: clock.FrameRef{Track: "main", Seq: 0}, PTS: 0,
		Rate: cfg.OutRate, Digest: hex.EncodeToString(sum[:]), PNG: png,
	}); err != nil {
		t.Fatal(err)
	}
	_, err = eng.Run()
	ce, ok := clock.AsError(err)
	if !ok || ce.Kind != clock.KindHold {
		t.Fatalf("want hold-window fault at frame 4, got %v", err)
	}
}

func TestSameSeqDifferentDigestRejected(t *testing.T) {
	work := t.TempDir()
	eng, _ := NewEngine(baseConfig(work, 4))
	cfg := sample.DefaultConfig(3, 1, 4)
	a := sample.GenerateFrame(cfg, 0, 0, sample.FaultNone)
	_ = eng.Observe(FrameInput{Ref: a.Rec.Ref(), PTS: 0, Rate: cfg.Rate, Digest: a.Rec.SHA256, PNG: a.PNG})
	// Second observation at the same PTS (different digest) must fail.
	err := eng.Observe(FrameInput{
		Ref:   clock.FrameRef{Track: "main", Seq: 0},
		PTS:   0, Rate: cfg.Rate, Digest: hex.EncodeToString(make([]byte, 32)), PNG: a.PNG,
	})
	if ce, ok := clock.AsError(err); !ok || ce.Kind != clock.KindOrder {
		t.Fatalf("want order fault on duplicate pts, got %v", err)
	}
}

func TestOverflowFrameIndex(t *testing.T) {
	work := t.TempDir()
	cfg := baseConfig(work, 0)
	cfg.Total = 0
	eng, _ := NewEngine(cfg)
	// Force a plan build at a huge index directly through the builder.
	_, err := eng.builder.BuildPlan(1<<62)
	if ce, ok := clock.AsError(err); !ok || ce.Kind != clock.KindOverflow {
		t.Fatalf("want overflow, got %v", err)
	}
}

func TestCacheTamperTriggersRecompute(t *testing.T) {
	cfg := sample.DefaultConfig(9, 2, 8)
	work := t.TempDir()
	eng, _ := NewEngine(baseConfig(work, 8))
	ingest(t, eng, cfg)
	if _, err := eng.Run(); err != nil {
		t.Fatal(err)
	}
	baseline := eng.Checkpoint().Results()

	// Tamper every cached blob, then reset ONLY the checkpoint so the next
	// engine rebuilds every frame against a poisoned cache (a full resume
	// would otherwise find the ledger complete and never touch the cache).
	tamperCacheBlobs(t, work+"/cache")
	if err := os.Remove(filepath.Join(work, "checkpoint.json")); err != nil {
		t.Fatal(err)
	}

	var quarantined int
	c2 := baseConfig(work, 8)
	c2.OnQuarantine = func(bc clock.BadCase) {
		if bc.Phase == clock.PhaseCache && bc.FrameLoc {
			quarantined++
		}
	}
	eng2, _ := NewEngine(c2)
	ingest(t, eng2, cfg)
	done, err := eng2.Run()
	if err != nil || !done {
		t.Fatalf("post-tamper run: %v %v", done, err)
	}
	if quarantined == 0 {
		t.Fatal("tampered blobs must be quarantined before recompute")
	}
	var cacheFaults int
	for _, bc := range eng2.bad {
		if bc.Phase == clock.PhaseCache && bc.FrameLoc {
			cacheFaults++
		}
	}
	if cacheFaults == 0 {
		t.Fatal("recompute after tamper must record frame-located cache faults")
	}
	for i, r := range eng2.Checkpoint().Results() {
		if r.OutputSHA != baseline[i].OutputSHA {
			t.Fatalf("recomputed frame %d hash drifted", i)
		}
	}
}

func tamperCacheBlobs(t *testing.T, dir string) {
	t.Helper()
	entries, err := readDirPNG(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range entries {
		appendBytes(t, p)
	}
}

func readDirPNG(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(p, ".png") {
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

func appendBytes(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write([]byte{0xDE, 0xAD, 0xBE, 0xEF}); err != nil {
		t.Fatal(err)
	}
}

var _ = store.FrameResult{} // keep store import meaningful across edits
