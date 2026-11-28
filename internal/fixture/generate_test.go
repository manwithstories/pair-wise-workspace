package fixture

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"metaaudit/internal/segfile"
)

func TestGenerateBaselineStructure(t *testing.T) {
	root := filepath.Join(t.TempDir(), "pkg")
	spec := Spec{Root: root, Variants: 2, Segments: 4, Faults: map[string]bool{}}
	if err := Generate(spec); err != nil {
		t.Fatal(err)
	}
	master, err := os.ReadFile(MasterPath(root))
	if err != nil {
		t.Fatal(err)
	}
	text := string(master)
	if strings.Count(text, "#EXT-X-STREAM-INF") != 2 {
		t.Fatalf("master variant count wrong:\n%s", text)
	}
	for vi := 0; vi < 2; vi++ {
		for seq := 0; seq < 4; seq++ {
			p := filepath.Join(root, fmtVariant(vi), fmtSeg(seq))
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatalf("missing %s: %v", p, err)
			}
			frames, err := segfile.Decode(data)
			if err != nil {
				t.Fatalf("baseline segment must decode cleanly: %v", err)
			}
			if len(frames) < 5 {
				t.Fatalf("segment %s has %d frames", p, len(frames))
			}
		}
	}
}

func TestGenerateInjectsAllFaults(t *testing.T) {
	root := filepath.Join(t.TempDir(), "pkg")
	spec := Spec{
		Root: root, Variants: 2, Segments: 6,
		Faults: map[string]bool{
			FaultTail: true, FaultCRC: true, FaultIndexGap: true, FaultPTSReset: true,
		},
	}
	if err := Generate(spec); err != nil {
		t.Fatal(err)
	}

	// index-gap: v1 playlist contains an EXT-X-GAP marker.
	v1pl, err := os.ReadFile(filepath.Join(root, "v1", "index.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(v1pl), "#EXT-X-GAP") {
		t.Fatal("index-gap fault not present in v1 playlist")
	}

	// crc: v0 seg1 fails CRC with a precise offset.
	crcData, err := os.ReadFile(filepath.Join(root, "v0", "seg1.seg"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := segfile.Decode(crcData); err == nil {
		t.Fatal("expected CRC fault on v0/seg1")
	}

	// tail: last variant's last segment is truncated.
	tailData, err := os.ReadFile(filepath.Join(root, "v1", "seg5.seg"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = segfile.Decode(tailData)
	var trunc *segfile.TruncationError
	if !errors.As(err, &trunc) {
		t.Fatalf("want TruncationError, got %v", err)
	}
	if trunc.Offset <= 0 {
		t.Fatal("truncation offset not reported")
	}

	// pts-reset: v0 penultimate segment timestamps are backwards relative
	// to the previous segment.
	prev, _ := os.ReadFile(filepath.Join(root, "v0", "seg3.seg"))
	reset, _ := os.ReadFile(filepath.Join(root, "v0", "seg4.seg"))
	pf, _ := segfile.Decode(prev)
	rf, err := segfile.Decode(reset)
	if err != nil {
		t.Fatalf("reset segment should still parse: %v", err)
	}
	if rf[0].PTS >= pf[len(pf)-1].PTS {
		t.Fatalf("pts-reset not injected: %d >= %d", rf[0].PTS, pf[len(pf)-1].PTS)
	}
}

func TestGenerateDeterministic(t *testing.T) {
	spec := func(root string) Spec {
		return Spec{Root: root, Variants: 2, Segments: 3,
			Faults: map[string]bool{FaultCRC: true}}
	}
	r1 := filepath.Join(t.TempDir(), "a")
	r2 := filepath.Join(t.TempDir(), "b")
	if err := Generate(spec(r1)); err != nil {
		t.Fatal(err)
	}
	if err := Generate(spec(r2)); err != nil {
		t.Fatal(err)
	}
	a, err := os.ReadFile(filepath.Join(r1, "v0", "seg1.seg"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(r2, "v0", "seg1.seg"))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatal("fixture generation not deterministic")
	}
}

func TestRejectsTooFewVariants(t *testing.T) {
	if err := Generate(Spec{Root: t.TempDir(), Variants: 1}); err == nil {
		t.Fatal("expected rejection of single variant")
	}
}

func fmtVariant(vi int) string { return fmt.Sprintf("v%d", vi) }
func fmtSeg(seq int) string    { return fmt.Sprintf("seg%d.seg", seq) }
