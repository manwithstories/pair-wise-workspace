package remux

import (
	"bytes"
	"context"
	"testing"

	"github.com/asticode/go-astits"

	"mediad/internal/demux"
)

func laneSet() []Lane {
	v := Lane{PID: 0x100, StreamType: astits.StreamTypeH264Video, Kind: demux.KindVideo}
	a := Lane{PID: 0x101, StreamType: astits.StreamTypeAACAudio, Kind: demux.KindAudio}
	for i := 0; i < 6; i++ {
		v.Samples = append(v.Samples, demux.Sample{
			PID: 0x100, Kind: demux.KindVideo, PTS: int64(90000 + i*3000),
			Data: bytes.Repeat([]byte{byte(0x40 + i)}, 300), Position: 2 * i,
		})
		a.Samples = append(a.Samples, demux.Sample{
			PID: 0x101, Kind: demux.KindAudio, PTS: int64(90000 + i*3000),
			Data: bytes.Repeat([]byte{byte(0x80 + i)}, 90), Position: 2*i + 1,
		})
	}
	return []Lane{v, a}
}

func TestWriteProducesValidTS(t *testing.T) {
	lanes := laneSet()
	var buf bytes.Buffer
	res, err := Write(context.Background(), &buf, lanes, Options{PCRPID: 0x100})
	if err != nil {
		t.Fatal(err)
	}
	if res.Packets*astits.MpegTsPacketSize != int(res.Bytes) {
		t.Fatalf("packet framing: %d packets for %d bytes", res.Packets, res.Bytes)
	}
	if res.SamplesWritten != 12 {
		t.Fatalf("samples written = %d", res.SamplesWritten)
	}
	// Re-demux and verify payloads untouched.
	out, err := demux.Demux(context.Background(), bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Streams) != 2 {
		t.Fatalf("round-trip streams = %d", len(out.Streams))
	}
	var video []demux.Sample
	for _, s := range out.Samples {
		if s.PID == 0x100 {
			video = append(video, s)
		}
	}
	if len(video) != len(lanes[0].Samples) {
		t.Fatalf("round-trip video samples = %d", len(video))
	}
	for i := range video {
		if !bytes.Equal(video[i].Data, lanes[0].Samples[i].Data) {
			t.Fatalf("sample %d payload changed on round trip", i)
		}
	}
	if !out.HasPCR {
		t.Fatal("expected PCR in output")
	}
}

func TestWriteDeterministic(t *testing.T) {
	lanes := laneSet()
	var a, b bytes.Buffer
	r1, err := Write(context.Background(), &a, lanes, Options{PCRPID: 0x100})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := Write(context.Background(), &b, lanes, Options{PCRPID: 0x100})
	if err != nil {
		t.Fatal(err)
	}
	if r1.SHA256 != r2.SHA256 {
		t.Fatalf("sha mismatch: %s vs %s", r1.SHA256, r2.SHA256)
	}
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("byte streams differ between identical runs")
	}
}

func TestPayloadDigestStableAndSensitive(t *testing.T) {
	lanes := laneSet()
	d1 := PayloadDigest(lanes)
	d2 := PayloadDigest(lanes)
	if d1 != d2 {
		t.Fatal("digest not stable")
	}
	altered := laneSet()
	altered[0].Samples[2].Data = append([]byte(nil), altered[0].Samples[2].Data...)
	altered[0].Samples[2].Data[0] ^= 0xff
	if PayloadDigest(altered) == d1 {
		t.Fatal("digest should change when payload changes")
	}
	// Reordering lanes must not change the digest (it sorts by PID).
	rev := []Lane{lanes[1], lanes[0]}
	if PayloadDigest(rev) != d1 {
		t.Fatal("digest depends on lane slice order")
	}
}

func TestOrderedSamples(t *testing.T) {
	lanes := laneSet()
	got := OrderedSamples(lanes)
	for i := 1; i < len(got); i++ {
		if got[i].Position < got[i-1].Position {
			t.Fatalf("order violated at %d", i)
		}
	}
	if len(got) != 12 {
		t.Fatalf("merged samples = %d", len(got))
	}
}

func TestWriteRejectsDuplicatePID(t *testing.T) {
	lanes := laneSet()
	lanes[1].PID = lanes[0].PID
	var buf bytes.Buffer
	if _, err := Write(context.Background(), &buf, lanes, Options{}); err == nil {
		t.Fatal("expected duplicate PID error")
	}
}

func TestWriteEmpty(t *testing.T) {
	var buf bytes.Buffer
	if _, err := Write(context.Background(), &buf, nil, Options{}); err == nil {
		t.Fatal("expected error for empty lanes")
	}
}

func TestWritePreservesDTS(t *testing.T) {
	l := Lane{PID: 0x120, StreamType: astits.StreamTypeH264Video, Kind: demux.KindVideo}
	for i := 0; i < 4; i++ {
		l.Samples = append(l.Samples, demux.Sample{
			PID: 0x120, Kind: demux.KindVideo,
			PTS: int64(90000 + i*3000), DTS: int64(90000 + i*3000 - 3000),
			Data: bytes.Repeat([]byte{0x11}, 100), Position: i,
		})
	}
	var buf bytes.Buffer
	if _, err := Write(context.Background(), &buf, []Lane{l}, Options{PCRPID: l.PID}); err != nil {
		t.Fatal(err)
	}
	out, err := demux.Demux(context.Background(), bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range out.Samples {
		if s.DTS >= 0 && s.DTS != s.PTS {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("DTS lost in remux: %+v", out.Samples)
	}
}
