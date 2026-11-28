package normalize

import (
	"testing"

	"github.com/clearliu/archivectl/internal/clock"
)

// TestResamplePreservesTimelineAcross44100 checks that a 44.1 kHz source mapped
// to a 48 kHz delivery keeps every output frame's source index within one frame
// of the exact rational position, so downstream boundaries stay exact.
func TestResamplePreservesTimelineAcross44100(t *testing.T) {
	const srcFrames = 44100
	src := make([]int32, srcFrames*2)
	for i := 0; i < srcFrames; i++ {
		src[i*2] = int32(i % 1000)
	}
	cfg := Config{
		SourceRate: 44100, SourceBits: 24, SourceChan: 2,
		TargetRate: 48000, TargetBits: 24, TargetChan: 2,
		ChannelMap: []int{0, 1},
	}
	res, err := Normalize(src, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Frames) != 48000 {
		t.Fatalf("frames=%d want 48000", len(res.Frames))
	}
	srcClock, _ := clock.New(44100)
	var worst int64
	for i, f := range res.Frames {
		// The source position of output frame i measured at 48 kHz converts to
		// the source timeline at 44.1 kHz.
		exact, _ := srcClock.SamplesAt(48000, int64(i))
		d := f.SourceIndex - exact
		if d < 0 {
			d = -d
		}
		if d > worst {
			worst = d
		}
	}
	if worst > 1 {
		t.Fatalf("source index drifts by %d frames from the rational position", worst)
	}
}

// TestUpsampleFrom22050 exercises a non-trivial integer ratio into 48 kHz.
func TestUpsampleFrom22050(t *testing.T) {
	src := make([]int32, 22050)
	cfg := Config{
		SourceRate: 22050, SourceBits: 24, SourceChan: 1,
		TargetRate: 48000, TargetBits: 24, TargetChan: 1,
		ChannelMap: []int{0},
	}
	res, err := Normalize(src, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Frames) != 48000 {
		t.Fatalf("frames=%d want 48000", len(res.Frames))
	}
	if res.Frames[len(res.Frames)-1].SourceIndex > 22049 {
		t.Fatalf("last source index %d exceeds source length", res.Frames[len(res.Frames)-1].SourceIndex)
	}
}
