package media

import "testing"

func TestFixtureProbeRoundTripProbe(t *testing.T) {
	spec := FixtureSpec{
		Name: "studio.mp4", Format: "mp4", Width: 64, Height: 48,
		FPS: 25, Frames: 12, ContainerRotation: 90,
		Color: &ColorDesc{Primaries: "bt709", Transfer: "bt709", Space: "bt709", Range: "mpeg"},
		Seed:  17,
	}
	data, err := GenerateFixture(spec)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	t.Logf("generated %d bytes", len(data))
	res, err := ProbeBytes(spec.Name, data, nil)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	for _, tr := range res.Tracks {
		t.Logf("track %d %s %s %dx%d dur=%dus rot=%v color=%v",
			tr.Index, tr.MediaType, tr.Codec, tr.Width, tr.Height,
			tr.DurationUs, tr.Rotation, tr.Color)
	}
	if len(res.Packets) == 0 {
		t.Fatal("no packets demuxed")
	}
}

func TestFixtureTruncationOffset(t *testing.T) {
	spec := FixtureSpec{
		Name: "clip.mp4", Format: "mp4", Width: 32, Height: 24,
		FPS: 25, Frames: 8, Seed: 3,
	}
	data, err := GenerateFixture(spec)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	cut := len(data) * 3 / 4
	res, err := ProbeBytes(spec.Name, data[:cut], nil)
	if err == nil {
		t.Fatal("expected truncation error")
	}
	t.Logf("truncated at %d, reported fail_off=%d packets=%d", cut, res.FailOff, len(res.Packets))
	if res.FailOff < 0 {
		t.Fatal("no fail offset recorded")
	}
}
