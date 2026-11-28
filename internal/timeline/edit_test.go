package timeline

import (
	"testing"

	"bcast/internal/fault"
	"bcast/internal/mediatime"
)

func twoClipTimeline() *Timeline {
	return &Timeline{Tracks: []Track{{
		ID: 1, Kind: "audio",
		Clips: []Clip{
			{TrackID: 1, Source: "a", In: mediatime.Micro(250000), Out: mediatime.Micro(2250000)},
			{TrackID: 1, Source: "a", In: mediatime.Micro(3000000), Out: mediatime.Micro(5000000)},
		},
		Transitions: []Transition{{Kind: "crossfade", Dur: mediatime.Micro(500000)}},
	}}}
}

func TestValidateRejectsBadCuts(t *testing.T) {
	tl := &Timeline{Tracks: []Track{{
		ID: 1, Kind: "audio",
		Clips: []Clip{{TrackID: 1, In: mediatime.Seconds(2), Out: mediatime.Seconds(1)}},
	}}}
	if err := tl.Validate(); !fault.Is(err, fault.KindCorrupt) {
		t.Fatalf("want corrupt, got %v", err)
	}
}

func TestValidateRejectsOversizedTransition(t *testing.T) {
	tl := twoClipTimeline()
	tl.Tracks[0].Transitions[0].Dur = mediatime.Seconds(3)
	if err := tl.Validate(); !fault.Is(err, fault.KindCorrupt) {
		t.Fatalf("want corrupt, got %v", err)
	}
}

func TestAudioPlanSampleAccuracy(t *testing.T) {
	tl := twoClipTimeline()
	segs, err := tl.AudioPlan(1, 48000)
	if err != nil {
		t.Fatal(err)
	}
	if len(segs) != 2 {
		t.Fatalf("got %d segments", len(segs))
	}
	// Clip 1: 250ms..2250ms = 2.0s = 96000 samples (±1).
	if n := segs[0].SrcEnd - segs[0].SrcStart; n < 95999 || n > 96001 {
		t.Fatalf("clip1 len %d", n)
	}
	// Clip 2 starts 0.5s before clip 1 ends (crossfade overlap).
	if segs[1].DstStart != segs[0].DstEnd-24000 {
		t.Fatalf("overlap mismatch: %+v", segs)
	}
	if segs[0].FadeOut != 24000 || segs[1].FadeIn != 24000 {
		t.Fatalf("fades: %+v", segs)
	}
	// Total: 2.0s + 2.0s - 0.5s = 3.5s = 168000 samples.
	if total := segs[1].DstEnd; total < 167999 || total > 168001 {
		t.Fatalf("total %d", total)
	}
}

func TestMixSegmentsCrossfade(t *testing.T) {
	// Two constant-level clips of 100 samples, 10-sample crossfade.
	src := make([]float64, 200)
	for i := range src {
		src[i] = 1.0
	}
	segs := []Segment{
		{SrcStart: 0, SrcEnd: 100, DstStart: 0, DstEnd: 100, FadeOut: 10},
		{SrcStart: 100, SrcEnd: 200, DstStart: 90, DstEnd: 190, FadeIn: 10},
	}
	out := MixSegments(src, 1, segs)
	if len(out) != 190 {
		t.Fatalf("len %d", len(out))
	}
	// Unity gain must be preserved through the crossfade (g + (1-g) = 1).
	for i := 85; i < 105; i++ {
		if out[i] < 0.999 || out[i] > 1.001 {
			t.Fatalf("crossfade dip at %d: %f", i, out[i])
		}
	}
}

func TestPTSChecker(t *testing.T) {
	c := NewPTSChecker()
	for _, pts := range []int64{0, 3000, 6000} {
		if err := c.Check(0, pts); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Check(0, 5999); !fault.Is(err, fault.KindNonMonotonicPTS) {
		t.Fatalf("want non-monotonic pts fault, got %v", err)
	}
	// Other tracks are independent.
	if err := c.Check(1, 0); err != nil {
		t.Fatal(err)
	}
}
