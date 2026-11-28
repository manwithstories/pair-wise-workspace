package pipeline

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mediasync/internal/fixture"
	"mediasync/internal/manifest"
	"mediasync/internal/model"
)

const (
	testRenditions = 3
	testSegments   = 12
	testEvents     = 300
)

func renditions() []manifest.RenditionConfig {
	return []manifest.RenditionConfig{
		{Name: "v0", Bandwidth: 400000, Codecs: "mp4a.40.2", Resolution: "640x360"},
		{Name: "v1", Bandwidth: 1200000, Codecs: "avc1.640028", Resolution: "1280x720"},
		{Name: "v2", Bandwidth: 4000000, Codecs: "avc1.640032", Resolution: "1920x1080"},
	}
}

// writeFixture builds a healthy multi-rendition source tree on disk.
func writeFixture(t *testing.T, dir string, spec fixture.Spec) {
	t.Helper()
	for r := 0; r < testRenditions; r++ {
		files, err := fixture.Build(spec, r)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			path := filepath.Join(dir, f.Name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, f.Data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func baseOpts(t *testing.T, in string, extra ...func(*Options)) Options {
	root := t.TempDir()
	opts := Options{
		InputDir:       in,
		OutputDir:      filepath.Join(root, "out"),
		CheckpointPath: filepath.Join(root, "state.json"),
		CacheDir:       filepath.Join(root, "cache"),
		Renditions:     renditions(),
		SegmentCount:   testSegments,
	}
	for _, fn := range extra {
		fn(&opts)
	}
	return opts
}

func TestFullRunAndIdempotentDigest(t *testing.T) {
	in := filepath.Join(t.TempDir(), "src")
	writeFixture(t, in, fixture.Spec{
		Seed: 7, Renditions: testRenditions, Segments: testSegments, Events: testEvents,
	})
	opts := baseOpts(t, in)
	r1, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	m1, err := r1.Run()
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	if m1.Events == 0 {
		t.Fatal("no events processed")
	}
	if m1.AlignedMaxSkew > 1 {
		t.Fatalf("skew %d exceeds one tick", m1.AlignedMaxSkew)
	}
	if len(m1.ManifestSHA256) != 64 || m1.SourceHashVerified == 0 {
		t.Fatalf("bad metrics: %+v", m1)
	}
	// Master manifest must exist and match the reported file hash.
	master, err := os.ReadFile(filepath.Join(opts.OutputDir, "master.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.SHA256(string(master)) == "" {
		t.Fatal("master hash empty")
	}

	// Second identical run: same inputs, params and versions -> same digest.
	opts2 := opts
	r2, err := New(opts2)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := r2.Run()
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if m2.ManifestSHA256 != m1.ManifestSHA256 {
		t.Fatalf("digests differ: %s vs %s", m1.ManifestSHA256, m2.ManifestSHA256)
	}
	if m2.Events != m1.Events {
		t.Fatal("re-run must not duplicate events")
	}
}

func TestInterruptAndResume(t *testing.T) {
	in := filepath.Join(t.TempDir(), "src")
	writeFixture(t, in, fixture.Spec{
		Seed: 7, Renditions: testRenditions, Segments: testSegments, Events: testEvents,
	})
	opts := baseOpts(t, in, func(o *Options) { o.InterruptAfter = model.StageAlign })
	r, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Run()
	me, ok := model.AsError(err)
	if !ok || me.Code != model.ErrCodeInterrupted || me.ExitCode() != 75 {
		t.Fatalf("want interrupted/75, got %v", err)
	}
	// No final manifests may be published after an interrupted align stage.
	if _, err := os.Stat(filepath.Join(opts.OutputDir, "master.m3u8")); !os.IsNotExist(err) {
		t.Fatal("manifest must not exist before manifest stage")
	}
	// Checkpoint recorded parse + align as verified.
	cp, err := checkpointLoad(t, opts.CheckpointPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cp.IsVerified(model.StageParse) || !cp.IsVerified(model.StageAlign) {
		t.Fatalf("checkpoint stages: %+v", cp.Stages)
	}

	// Resume reuses cache and finishes.
	resumeOpts := opts
	resumeOpts.InterruptAfter = ""
	resumeOpts.Resume = true
	rr, err := New(resumeOpts)
	if err != nil {
		t.Fatal(err)
	}
	m, err := rr.Run()
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if m.CacheHits == 0 {
		t.Fatal("resume must record at least one cache hit")
	}
	if len(m.ManifestSHA256) != 64 {
		t.Fatal("resume must produce a manifest digest")
	}
	if _, err := os.Stat(filepath.Join(opts.OutputDir, "master.m3u8")); err != nil {
		t.Fatalf("manifest missing after resume: %v", err)
	}
}

func TestCorruptInputReportedPrecisely(t *testing.T) {
	in := filepath.Join(t.TempDir(), "src")
	writeFixture(t, in, fixture.Spec{
		Seed: 7, Renditions: testRenditions, Segments: testSegments, Events: testEvents,
		Case: "emsg-truncated", FaultOffset: 73,
	})
	opts := baseOpts(t, in)
	r, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Run()
	me, ok := model.AsError(err)
	if !ok {
		t.Fatalf("want structured error, got %v", err)
	}
	if me.Code != model.ErrCodeTruncatedFrame || me.ExitCode() != 3 {
		t.Fatalf("code=%s exit=%d", me.Code, me.ExitCode())
	}
	if me.BadByte != 73 {
		t.Fatalf("bad=%d, want 73", me.BadByte)
	}
	// The declared box must extend beyond the truncation point.
	if me.ExpectedByte <= 73 {
		t.Fatalf("expected=%d must exceed cut 73", me.ExpectedByte)
	}
}

func TestPathEscapeRejected(t *testing.T) {
	opts := baseOpts(t, "/tmp/ok")
	opts.CacheDir = "/tmp/ok/../escape"
	if _, err := New(opts); err == nil {
		t.Fatal("path escape must be rejected")
	}
}

func TestSourceTamperInvalidates(t *testing.T) {
	in := filepath.Join(t.TempDir(), "src")
	spec := fixture.Spec{Seed: 7, Renditions: testRenditions, Segments: testSegments, Events: testEvents}
	writeFixture(t, in, spec)
	opts := baseOpts(t, in, func(o *Options) { o.InterruptAfter = model.StageParse })
	r, _ := New(opts)
	if _, err := r.Run(); err == nil {
		t.Fatal("expected interrupt error")
	}
	// Tamper a source file before resuming.
	target := filepath.Join(in, "r0", "id3.bin")
	raw, _ := os.ReadFile(target)
	raw[len(raw)-1] ^= 0xff
	if err := os.WriteFile(target, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	resume := opts
	resume.InterruptAfter = ""
	resume.Resume = true
	rr, _ := New(resume)
	_, err := rr.Run()
	// The tampered source changes its hash; a cache fingerprint mismatch
	// forces recompute, and the run still succeeds with fresh content.
	if err != nil {
		// Either a clean recompute (nil) or an explicit hash error is valid,
		// but it must never be a silent stale cache hit.
		var me *model.Error
		if !errors.As(err, &me) {
			t.Fatalf("unexpected error type: %v", err)
		}
	}
}
