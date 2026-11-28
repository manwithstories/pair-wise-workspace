package analyze

import (
	"testing"

	"github.com/clearliu/archivectl/internal/normalize"
)

// render builds a normalize.Result directly from a simple amplitude plan so
// analysis can be tested without the whole pipeline.
func render(bits, ch int, amp []int32) *normalize.Result {
	r := &normalize.Result{Rate: 48000, Bits: bits, Channels: ch, SourceFrames: int64(len(amp))}
	full := int32(int64(1) << (bits - 1))
	for i, a := range amp {
		s := make([]int32, ch)
		for c := range s {
			s[c] = a * full / 100
		}
		r.Frames = append(r.Frames, normalize.Frame{SourceIndex: int64(i), Samples: s})
	}
	return r
}

func TestAnalyzeSingleTone(t *testing.T) {
	amp := make([]int32, 48000)
	for i := 2000; i < 20000; i++ {
		amp[i] = 50
	}
	res, err := Analyze(render(24, 2, amp), DefaultConfig(48000))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Segments) != 1 {
		t.Fatalf("segments=%d want 1: %+v", len(res.Segments), res.Segments)
	}
	seg := res.Segments[0]
	if seg.SourceStart < 1700 || seg.SourceStart > 2300 {
		t.Fatalf("segment start=%d want ~2000", seg.SourceStart)
	}
	if seg.SourceEnd < 19700 || seg.SourceEnd > 20300 {
		t.Fatalf("segment end=%d want ~20000", seg.SourceEnd)
	}
	if len(res.Silences) != 2 {
		t.Fatalf("silences=%d want 2: %+v", len(res.Silences), res.Silences)
	}
	if res.Silences[0].SourceStart != 0 {
		t.Fatalf("leading silence must start at source frame 0, got %+v", res.Silences[0])
	}
	if res.Silences[1].SourceEnd != 48000 {
		t.Fatalf("trailing silence must end at source end, got %+v", res.Silences[1])
	}
}

func TestHysteresisKeepsDipInOneSegment(t *testing.T) {
	// one tone with a short 100 ms dip in the middle: shorter than the 300 ms
	// minimum silence, so hysteresis + merge must keep a single segment.
	amp := make([]int32, 24000)
	for i := 1000; i < 23000; i++ {
		amp[i] = 60
	}
	for i := 11000; i < 15800; i++ { // 4800 frames = 100 ms
		amp[i] = 0
	}
	res, err := Analyze(render(24, 1, amp), DefaultConfig(48000))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Segments) != 1 {
		t.Fatalf("dip split the segment: %+v", res.Segments)
	}
}

func TestHysteresisSplitsLongGap(t *testing.T) {
	amp := make([]int32, 48000)
	for i := 1000; i < 15000; i++ {
		amp[i] = 60
	}
	for i := 30000; i < 46000; i++ {
		amp[i] = 60
	}
	res, err := Analyze(render(24, 1, amp), DefaultConfig(48000))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Segments) != 2 {
		t.Fatalf("segments=%d want 2: %+v", len(res.Segments), res.Segments)
	}
	if res.Segments[0].SourceEnd > res.Segments[1].SourceStart {
		t.Fatal("segments overlap")
	}
	var gap int64
	for _, s := range res.Silences {
		if s.SourceStart >= res.Segments[0].SourceEnd && s.SourceEnd <= res.Segments[1].SourceStart {
			gap += s.Frames
		}
	}
	if gap != res.Segments[1].SourceStart-res.Segments[0].SourceEnd {
		t.Fatalf("silence does not tile the gap: gap=%d", gap)
	}
}

func TestSegmentsSnapToSourceFrames(t *testing.T) {
	amp := make([]int32, 5000)
	for i := 1000; i < 3000; i++ {
		amp[i] = 40
	}
	res, err := Analyze(render(24, 2, amp), DefaultConfig(48000))
	if err != nil {
		t.Fatal(err)
	}
	for _, seg := range res.Segments {
		if seg.SourceStart < 0 || seg.SourceEnd > 5000 || seg.SourceEnd <= seg.SourceStart {
			t.Fatalf("segment not aligned: %+v", seg)
		}
	}
	for _, s := range res.Silences {
		if s.SourceStart < 0 || s.SourceEnd > 5000 {
			t.Fatalf("silence not aligned: %+v", s)
		}
	}
}

func TestFingerprintIsDeterministic(t *testing.T) {
	amp := make([]int32, 10000)
	for i := 1000; i < 7000; i++ {
		amp[i] = 30 + int32(i%5)
	}
	a, err := Analyze(render(24, 2, amp), DefaultConfig(48000))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Analyze(render(24, 2, amp), DefaultConfig(48000))
	if err != nil {
		t.Fatal(err)
	}
	if a.Fingerprint.Hash != b.Fingerprint.Hash {
		t.Fatalf("fingerprints differ: %s vs %s", a.Fingerprint.Hash, b.Fingerprint.Hash)
	}
	if a.Segments[0].Fingerprint != b.Segments[0].Fingerprint {
		t.Fatal("segment fingerprints differ")
	}
	// Changing the signal must change the fingerprint.
	amp[2000] = 90
	c, _ := Analyze(render(24, 2, amp), DefaultConfig(48000))
	if c.Fingerprint.Hash == a.Fingerprint.Hash {
		t.Fatal("fingerprint did not change with content")
	}
}

func TestAnalyzeRejectsBadConfig(t *testing.T) {
	amp := make([]int32, 1000)
	r := render(24, 1, amp)
	bad := []Config{
		{Threshold: 0},
		{Threshold: 2},
		{Threshold: 0.1, Hysteresis: 1},
	}
	for i, c := range bad {
		if _, err := Analyze(r, c); err == nil {
			t.Fatalf("config %d should fail", i)
		}
	}
	if _, err := Analyze(&normalize.Result{Rate: 48000, Bits: 24, Channels: 1}, DefaultConfig(48000)); err == nil {
		t.Fatal("empty render should fail")
	}
}

func TestSilenceComplementTilesEveryFrame(t *testing.T) {
	amp := make([]int32, 30000)
	for i := 500; i < 9000; i++ {
		amp[i] = 50
	}
	for i := 14000; i < 25000; i++ {
		amp[i] = 50
	}
	res, err := Analyze(render(24, 2, amp), DefaultConfig(48000))
	if err != nil {
		t.Fatal(err)
	}
	type b struct{ start, end int64 }
	var all []b
	for _, s := range res.Segments {
		all = append(all, b{s.SourceStart, s.SourceEnd})
	}
	for _, s := range res.Silences {
		all = append(all, b{s.SourceStart, s.SourceEnd})
	}
	// sort by start
	for i := 0; i < len(all); i++ {
		for j := i + 1; j < len(all); j++ {
			if all[j].start < all[i].start {
				all[i], all[j] = all[j], all[i]
			}
		}
	}
	var cursor int64
	for _, x := range all {
		if x.start != cursor {
			t.Fatalf("gap/overlap at %d (region starts %d)", cursor, x.start)
		}
		cursor = x.end
	}
	if cursor != 30000 {
		t.Fatalf("coverage ends at %d want 30000", cursor)
	}
}
