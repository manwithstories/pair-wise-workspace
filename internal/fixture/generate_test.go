package fixture

import (
	"os"
	"path/filepath"
	"testing"

	"metaflow/internal/manifest"
	"metaflow/internal/model"
	"metaflow/internal/parse"
)

func generate(t *testing.T, opts Options) string {
	t.Helper()
	if opts.OutDir == "" {
		opts.OutDir = t.TempDir()
	}
	if opts.Seed == 0 {
		opts.Seed = 73
	}
	if err := Generate(opts); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	return opts.OutDir
}

func TestGenerateIsDeterministic(t *testing.T) {
	a := generate(t, Options{})
	b := generate(t, Options{})
	for _, name := range []string{"manifest.json", "cues.vtt", "chapters.jsonl", "tags.id3", "events.mp4", "annexb.h264"} {
		x, err := os.ReadFile(filepath.Join(a, name))
		if err != nil {
			t.Fatal(err)
		}
		y, err := os.ReadFile(filepath.Join(b, name))
		if err != nil {
			t.Fatal(err)
		}
		if string(x) != string(y) {
			t.Fatalf("%s differs between runs", name)
		}
	}
}

func TestGenerateSeedChangesContent(t *testing.T) {
	a := generate(t, Options{Seed: 1})
	b := generate(t, Options{Seed: 2})
	x, _ := os.ReadFile(filepath.Join(a, "cues.vtt"))
	y, _ := os.ReadFile(filepath.Join(b, "cues.vtt"))
	if string(x) == string(y) {
		t.Fatal("different seeds produced identical cues")
	}
}

func TestEveryTrackParsesToItsQuota(t *testing.T) {
	dir := generate(t, Options{})
	f, err := manifest.Load(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]int{
		TrackCue: cueCount, TrackChapter: chapterCount, TrackID3: id3Count,
		TrackEmsg: emsgCount, TrackSEI: seiCount,
	}
	var total int
	for i, tr := range f.Manifest.Tracks {
		n := 0
		err := parse.ParseTrack(tr, f.Manifest.Resolved[i], func(model.Record) error {
			n++
			return nil
		})
		if err != nil {
			t.Fatalf("track %d: %v", tr.TrackID, err)
		}
		if n != want[tr.TrackID] {
			t.Fatalf("track %d parsed %d want %d", tr.TrackID, n, want[tr.TrackID])
		}
		total += n
	}
	if total != DefaultEvents {
		t.Fatalf("total=%d want %d", total, DefaultEvents)
	}
}

func TestAnchorCoverageMatchesGeneratedTimes(t *testing.T) {
	dir := generate(t, Options{})
	f, err := manifest.Load(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	for i, tr := range f.Manifest.Tracks {
		last := tr.Anchors[len(tr.Anchors)-1]
		maxSource := int64(-1)
		err := parse.ParseTrack(tr, f.Manifest.Resolved[i], func(r model.Record) error {
			if r.SourceNs > maxSource {
				maxSource = r.SourceNs
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		limitNs := last.SourceTick * int64(1_000_000_000/tr.Timescale)
		if maxSource > limitNs {
			t.Fatalf("track %d has record at %d beyond anchor coverage %d", tr.TrackID, maxSource, limitNs)
		}
	}
}

func TestSEILengthDamageIsAtRequestedOffset(t *testing.T) {
	dir := generate(t, Options{Damage: "sei-length", DamageAt: 4096})
	data, err := os.ReadFile(filepath.Join(dir, "annexb.h264"))
	if err != nil {
		t.Fatal(err)
	}
	if data[4096] != 200 {
		t.Fatalf("byte at 4096 = %d, want the inflated size byte", data[4096])
	}
}

func TestEMSGOverflowDamage(t *testing.T) {
	dir := generate(t, Options{Damage: "emsg-overflow", DamageAt: 30000})
	f, err := manifest.Load(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var tr manifest.Track
	var path string
	for i, candidate := range f.Manifest.Tracks {
		if candidate.TrackID == TrackEmsg {
			tr, path = candidate, f.Manifest.Resolved[i]
		}
	}
	err = parse.ParseTrack(tr, path, func(model.Record) error { return nil })
	if err == nil {
		t.Fatal("expected emsg overflow to fail parsing")
	}
}

func TestVTTTruncationDamage(t *testing.T) {
	dir := generate(t, Options{Damage: "vtt-truncate", DamageAt: 20000})
	f, err := manifest.Load(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	err = parse.ParseTrack(f.Manifest.Tracks[0], f.Manifest.Resolved[0], func(model.Record) error { return nil })
	if err == nil {
		t.Fatal("expected truncated cue to fail parsing")
	}
}

func TestAnchorRegressDamageRejectedByManifest(t *testing.T) {
	dir := generate(t, Options{Damage: "anchor-regress"})
	if _, err := manifest.Load(filepath.Join(dir, "manifest.json")); err == nil {
		t.Fatal("expected manifest to reject regressing anchors")
	}
}
