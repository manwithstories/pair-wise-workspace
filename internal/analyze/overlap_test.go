package analyze

import (
	"testing"

	"github.com/clearliu/archivectl/internal/normalize"
)

// Two bursts separated by a gap longer than the minimum silence must not have
// overlapping refined boundaries after left/right extension onto the raw
// envelope.
func TestRefinementNoOverlap(t *testing.T) {
	amp := make([]int32, 32000)
	for i := 2000; i < 8000; i++ {
		amp[i] = 50
	}
	for i := 24000; i < 30000; i++ {
		amp[i] = 50
	}
	r := &normalize.Result{Rate: 48000, Bits: 24, Channels: 1, SourceRate: 48000, SourceFrames: int64(len(amp))}
	full := int32(int64(1) << 23)
	for i, a := range amp {
		r.Frames = append(r.Frames, normalize.Frame{SourceIndex: int64(i), Samples: []int32{a * full / 100}})
	}
	res, err := Analyze(r, DefaultConfig(48000))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Segments) != 2 {
		t.Fatalf("segments=%d want 2", len(res.Segments))
	}
	for i := 1; i < len(res.Segments); i++ {
		if res.Segments[i].SourceStart < res.Segments[i-1].SourceEnd {
			t.Fatalf("segments overlap: %+v", res.Segments)
		}
	}
}
