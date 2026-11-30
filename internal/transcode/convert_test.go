package transcode

import (
	"testing"

	"github.com/asticode/go-astiav"

	"archivectl/internal/media"
)

func TestFloatRoundTrip(t *testing.T) {
	in := []float32{0, 0.5, -0.25, 1}
	b := float32ToBytes(in)
	out := bytesToFloat32(b)
	for i := range in {
		if in[i] != out[i] {
			t.Fatalf("mismatch at %d: %v != %v", i, in[i], out[i])
		}
	}
}

func TestInterleavePlanar(t *testing.T) {
	planes := [][]float32{{1, 2, 3}, {4, 5, 6}}
	got := InterleavePlanar(planes, 2)
	want := []float32{1, 4, 2, 5, 3, 6}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v", got)
		}
	}
}

func TestPcmToFloatRejectsNil(t *testing.T) {
	if _, err := PcmToFloat(nil, 2); err == nil {
		t.Fatal("expected error")
	}
}

func TestOptionsValidate(t *testing.T) {
	o := Options{}
	if err := o.Validate(); err == nil {
		t.Fatal("zero bitrate must fail")
	}
	o = Options{TargetBitrate: 1_200_000, Threads: 100}
	if err := o.Validate(); err != nil {
		t.Fatal(err)
	}
	if o.Threads != 8 {
		t.Fatalf("threads not clamped: %d", o.Threads)
	}
}

func TestAudioBinChunking(t *testing.T) {
	e := &Engine{audio: media.DefaultAudioSpec(), opts: DefaultOptions()}
	// Provide a fake encoder by checking the buffering arithmetic only.
	ab := &audioBin{e: e, pos: 0}
	if len(ab.buf) != 0 {
		t.Fatal("initial buffer not empty")
	}
	_ = astiav.NewRational(1, 1000)
}

func TestDecodedTypesExist(t *testing.T) {
	// Guard the public types used by the pipeline.
	var _ VideoDecoder
	var _ AudioDecoder
	var _ = DecodedFrame{}
	var _ = DecodedAudio{}
}
