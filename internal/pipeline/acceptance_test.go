package pipeline

import (
	"os"
	"path/filepath"
	"testing"

	"archivist/internal/fixture"
)

// TestAcceptanceArtifacts runs the exact acceptance sequence in-process and
// checks the counts the terminal must print.
func TestAcceptanceArtifacts(t *testing.T) {
	in := genFixture(t, fixture.AllDamage())
	base := t.TempDir()
	resumed := filepath.Join(base, "resumed")
	clean := filepath.Join(base, "clean")

	if _, err := Run(Options{Input: in, Work: resumed, ChunkEvents: 256, InterruptAfter: 2}); err == nil {
		t.Fatal("first pass was not interrupted")
	}
	rr, err := Run(Options{Input: in, Work: resumed, ChunkEvents: 256})
	if err != nil {
		t.Fatal(err)
	}
	cr, err := Run(Options{Input: in, Work: clean, ChunkEvents: 256})
	if err != nil {
		t.Fatal(err)
	}
	if rr.BadInputs != 4 {
		t.Fatalf("bad_inputs=%d", rr.BadInputs)
	}
	if rr.OffsetErrorBytes != 0 {
		t.Fatalf("offset_error_bytes=%d", rr.OffsetErrorBytes)
	}
	if rr.AlignmentErrorTicks != 0 {
		t.Fatalf("alignment_error_ticks=%d", rr.AlignmentErrorTicks)
	}
	if rr.Segments != 36 {
		t.Fatalf("segments=%d", rr.Segments)
	}
	if rr.ResumeMillis >= 5000 {
		t.Fatalf("resume took %d ms", rr.ResumeMillis)
	}
	if rr.OutputSHA256 != cr.OutputSHA256 {
		t.Fatalf("digests differ")
	}
	// 36 media fragments: three playlists of twelve each.
	total := 0
	for _, rep := range []string{"r0", "r1", "r2"} {
		data, err := os.ReadFile(filepath.Join(rr.ManifestDir, rep+".m3u8"))
		if err != nil {
			t.Fatal(err)
		}
		total += countSegments(t, data)
	}
	if total != 36 {
		t.Fatalf("fragment total %d", total)
	}
}

func countSegments(t *testing.T, data []byte) int {
	t.Helper()
	n := 0
	for i := 0; i+8 <= len(data); i++ {
		if string(data[i:i+8]) == "#EXTINF:" {
			n++
		}
	}
	return n
}
