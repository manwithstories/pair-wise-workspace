package audio

import "testing"

func TestFFmpegBridgeConvertsStereoToS16(t *testing.T) {
	b, err := NewFFmpegBridge()
	if err != nil {
		t.Skipf("FFmpeg bridge unavailable: %v", err)
	}
	defer b.Free()

	const n = 4800
	left := make([]float64, n)
	right := make([]float64, n)
	for i := 0; i < n; i++ {
		left[i] = 0.25
		right[i] = -0.25
	}
	pcm, err := b.Convert(left, right)
	if err != nil {
		t.Fatal(err)
	}
	// Interleaved stereo s16: 4 bytes per output frame.
	if want := n * 2 * 2; len(pcm) != want {
		t.Fatalf("pcm bytes %d want %d", len(pcm), want)
	}
}

func TestFFmpegBridgeRejectsMismatchedChannels(t *testing.T) {
	b, err := NewFFmpegBridge()
	if err != nil {
		t.Skipf("FFmpeg bridge unavailable: %v", err)
	}
	defer b.Free()
	if _, err := b.Convert(make([]float64, 10), make([]float64, 8)); err == nil {
		t.Fatal("expected error for mismatched channel lengths")
	}
}
