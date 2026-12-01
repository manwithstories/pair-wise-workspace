package probe

import (
	"testing"

	"mediad/internal/fixture"
	"mediad/internal/manifest"
	"mediad/internal/mpx"
)

func generate(t *testing.T) (normal, damaged string) {
	t.Helper()
	dir := t.TempDir()
	n, d, err := fixture.Generate(dir, 41)
	if err != nil {
		t.Fatal(err)
	}
	return n, d
}

func loadManifest(t *testing.T, path string) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestScanNormalHasNoDamage(t *testing.T) {
	normalPath, _ := generate(t)
	m := loadManifest(t, normalPath)
	for i := range m.Sources {
		s := &m.Sources[i]
		rep, err := Scan(s, m.ResolvePath(s.Path))
		if err != nil {
			t.Fatalf("scan %s: %v", s.ID, err)
		}
		if len(rep.Damages) != 0 {
			t.Fatalf("source %s expected no damage, got %d", s.ID, len(rep.Damages))
		}
		if rep.LocateErrorPackets != 0 {
			t.Fatalf("locate error %d", rep.LocateErrorPackets)
		}
	}
}

func TestScanDamagedClassifiesFourKinds(t *testing.T) {
	_, damagedPath := generate(t)
	m := loadManifest(t, damagedPath)
	s := &m.Sources[0]
	rep, err := Scan(s, m.ResolvePath(s.Path))
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, d := range rep.Damages {
		kinds[d.Kind] = true
		if d.OffsetBytes <= 0 {
			t.Fatalf("damage missing byte offset: %+v", d)
		}
	}
	for _, want := range []string{"truncated_packet", "corrupt_packet",
		"index_gap", "illegal_timestamp"} {
		if !kinds[want] {
			t.Fatalf("missing damage kind %s, got %v", want, kinds)
		}
	}
	if rep.LocateErrorPackets > 1 {
		t.Fatalf("locate error %d exceeds one packet", rep.LocateErrorPackets)
	}
}

func TestTimelineMapMonotonic(t *testing.T) {
	normalPath, _ := generate(t)
	m := loadManifest(t, normalPath)
	s := &m.Sources[0]
	rep, err := Scan(s, m.ResolvePath(s.Path))
	if err != nil {
		t.Fatal(err)
	}
	seg := rep.BuildTimelineMap(1) // audio stream
	if len(seg) == 0 {
		t.Fatal("no audio segments mapped")
	}
	for i := 1; i < len(seg); i++ {
		if seg[i].MasterSample < seg[i-1].MasterSample {
			t.Fatalf("master sample went backwards at %d", i)
		}
	}
}

func TestMissingAudioBindingDetected(t *testing.T) {
	normalPath, _ := generate(t)
	m := loadManifest(t, normalPath)
	// camC is video-only but declares an optional audio binding.
	var camC *manifest.Source
	for i := range m.Sources {
		if m.Sources[i].ID == "camC" {
			camC = &m.Sources[i]
		}
	}
	if camC == nil {
		t.Fatal("camC missing from manifest")
	}
	rep, err := Scan(camC, m.ResolvePath(camC.Path))
	if err != nil {
		t.Fatal(err)
	}
	var binding manifest.StreamBinding
	for _, b := range camC.Streams {
		if b.Role == "audio" {
			binding = b
		}
	}
	if !rep.MissingAudioBinding(binding) {
		t.Fatal("expected missing-audio verdict for video-only camC")
	}
}

var _ = mpx.PacketMagic
