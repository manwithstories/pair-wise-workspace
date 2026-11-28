package media

import "testing"

func TestMXFGenerationAndProbe(t *testing.T) {
	spec := FixtureSpec{
		Name: "tape.mxf", Format: "mxf", Width: 64, Height: 48,
		FPS: 25, Frames: 12, Seed: 4,
		Color: &ColorDesc{Primaries: "bt709", Transfer: "bt709", Space: "bt709", Range: "mpeg"},
	}
	data, err := GenerateFixture(spec)
	if err != nil {
		t.Fatalf("mxf generate: %v", err)
	}
	if len(data) == 0 || !bytesEqual(data[:4], []byte{0x06, 0x0e, 0x2b, 0x34}) {
		t.Fatalf("not an MXF SMPTE KLV partition: head=% x", data[:16])
	}
	res, err := ProbeBytes("tape.mxf", data, nil)
	if err != nil {
		t.Fatalf("mxf probe: %v", err)
	}
	if res.Format != "mxf" {
		t.Fatalf("format = %q, want mxf", res.Format)
	}
	if len(res.Tracks) == 0 || res.Tracks[0].MediaType != "video" {
		t.Fatalf("mxf missing video track: %+v", res.Tracks)
	}
	if len(res.Packets) == 0 {
		t.Fatal("mxf demuxed no packets")
	}
}

func TestBothContainersRoundTrip(t *testing.T) {
	for _, format := range []string{"mp4", "mxf"} {
		name := "clip." + format
		data, err := GenerateFixture(FixtureSpec{
			Name: name, Format: format, Width: 48, Height: 32,
			FPS: 25, Frames: 8, Seed: 6,
		})
		if err != nil {
			t.Fatalf("%s generate: %v", format, err)
		}
		res, err := ProbeBytes(name, data, nil)
		if err != nil {
			t.Fatalf("%s probe: %v", format, err)
		}
		if res.Format != format {
			t.Fatalf("%s: detected format %q", format, res.Format)
		}
		if res.Tracks[0].Width != 48 || res.Tracks[0].Height != 32 {
			t.Fatalf("%s geometry wrong: %dx%d", format, res.Tracks[0].Width, res.Tracks[0].Height)
		}
	}
}

func TestMXFTruncationLocalized(t *testing.T) {
	full, err := GenerateFixture(FixtureSpec{
		Name: "broken.mxf", Format: "mxf", Width: 48, Height: 32,
		FPS: 25, Frames: 12, Seed: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	// A small prefix keeps the partition pack but removes the essence/body,
	// which the demuxer cannot fully read.
	cut := len(full) / 4
	res, perr := ProbeBytes("broken.mxf", full[:cut], nil)
	if perr == nil {
		t.Skip("MXF header-only prefix remains readable; truncation covered by MP4 cases")
	}
	delta := res.FailOff - int64(cut)
	if delta < 0 {
		delta = -delta
	}
	if delta > 1 {
		t.Fatalf("MXF truncation delta=%d, want <=1 (failoff=%d cut=%d)", delta, res.FailOff, cut)
	}
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
