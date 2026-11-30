package transcode

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asticode/go-astiav"

	"archivectl/internal/fixture"
	"archivectl/internal/media"
	"archivectl/internal/rtp"
	"archivectl/internal/rtpf"
)

// TestDecodeSynthesizedArchive decodes the first second of a generated archive
// end to end: depacketize, decode and confirm frames arrive. It guards the
// in-band parameter set path that lets a decoder start at any keyframe.
func TestDecodeSynthesizedArchive(t *testing.T) {
	astiav.SetLogLevel(astiav.LogLevelQuiet)
	syn, err := fixture.Generate(fixture.Options{DurationMS: 3000, FPS: 24, VideoWidth: 320, VideoHeight: 180})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "in.rtpf")
	if _, err := fixture.WriteRTPF(path, syn.Packets, fixture.Options{}); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	reader, err := rtpf.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	dep := rtp.NewDepacketizer(rtp.Video, 96)
	dec, err := NewVideoDecoder(media.DefaultVideoSpec(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	frames := 0
	for frames < 24 {
		rec, err := reader.Next()
		if err != nil {
			t.Fatalf("reader: %v", err)
		}
		if rec.Packet == nil || rec.Packet.PT != 96 {
			continue
		}
		units, err := dep.Push(rec)
		if err != nil {
			continue
		}
		for _, au := range units {
			got, err := dec.Decode(au)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			frames += len(got)
		}
	}
	if frames < 24 {
		t.Fatalf("only %d frames decoded", frames)
	}
}

func TestAudioDecodeRoundTrip(t *testing.T) {
	astiav.SetLogLevel(astiav.LogLevelQuiet)
	syn, err := fixture.Generate(fixture.Options{DurationMS: 1000, FPS: 24, VideoWidth: 320, VideoHeight: 180})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "in.rtpf")
	fixture.WriteRTPF(path, syn.Packets, fixture.Options{})
	f, _ := os.Open(path)
	defer f.Close()
	reader, _ := rtpf.NewReader(f)
	dep := rtp.NewDepacketizer(rtp.Audio, 111)
	dec, err := NewAudioDecoder(media.DefaultAudioSpec())
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	samples := 0
	for samples < 48000 {
		rec, err := reader.Next()
		if err != nil {
			t.Fatalf("reader: %v", err)
		}
		if rec.Packet == nil || rec.Packet.PT != 111 {
			continue
		}
		units, _ := dep.Push(rec)
		for _, au := range units {
			got, err := dec.Decode(au)
			if err != nil {
				t.Fatalf("decode audio: %v", err)
			}
			for _, d := range got {
				samples += d.Samples
			}
		}
	}
	if samples < 48000 {
		t.Fatalf("decoded %d samples, want >= 48000", samples)
	}
}
