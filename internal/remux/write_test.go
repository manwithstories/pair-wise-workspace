package remux

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"archivist/internal/demux"
	"archivist/internal/fanin"
	"archivist/internal/model"
)

func sampleBundle() *demux.Bundle {
	return &demux.Bundle{Records: []*demux.Record{
		{Kind: demux.KindFrame, TrackID: "v0", Rendition: "master", Seq: 0, Window: 0,
			Path: "frame/v0/master/0.png", Payload: []byte("MASTER-BYTES")},
		{Kind: demux.KindFrame, TrackID: "v0", Rendition: "master", Seq: 1, Window: 0,
			Path: "frame/v0/master/1.jpg", Payload: []byte("JPEG-BYTES")},
		{Kind: demux.KindFrame, TrackID: "v0", Rendition: "proxy180", Seq: 0, Window: 0,
			Path: "frame/v0/proxy180/0.png", Payload: []byte("PROXY-BYTES")},
		{Kind: demux.KindAudio, TrackID: "a0", Seq: 0, Window: 0,
			Path: "audio/a0/0.bin", Payload: []byte("AUDIO-RAW")},
	}}
}

func sampleReport() *fanin.Report {
	return &fanin.Report{
		VideoTrack: "v0", AudioTrack: "a0", Renditions: []string{"master", "proxy180"},
		FirstPTS: model.MustRat(90000, 1), LastEndPTS: model.MustRat(96006, 1),
		FrameCount: 2, AudioBlocks: 1, SampleSpan: 1024, AVSyncMaxMs: 0.5,
	}
}

func TestWritePreservesPayloadBytes(t *testing.T) {
	out, err := Write(sampleBundle(), sampleReport())
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(out.Archive), int64(len(out.Archive)))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]byte{
		"frame/v0/master/0.png":    []byte("MASTER-BYTES"),
		"frame/v0/master/1.jpg":    []byte("JPEG-BYTES"),
		"frame/v0/proxy180/0.png":  []byte("PROXY-BYTES"),
		"audio/a0/0.bin":           []byte("AUDIO-RAW"),
	}
	found := 0
	for _, f := range zr.File {
		if w, ok := want[f.Name]; ok {
			rc, _ := f.Open()
			var buf bytes.Buffer
			buf.ReadFrom(rc)
			rc.Close()
			if !bytes.Equal(buf.Bytes(), w) {
				t.Fatalf("payload re-encoded at %s", f.Name)
			}
			found++
		}
	}
	if found != len(want) {
		t.Fatalf("missing entries: got %d want %d", found, len(want))
	}
	for _, e := range out.Entries {
		s := sha256.Sum256(want[e.Path])
		if e.Hash != hex.EncodeToString(s[:]) {
			t.Fatalf("entry hash wrong for %s", e.Path)
		}
	}
}

func TestWriteDeterministic(t *testing.T) {
	out1, err := Write(sampleBundle(), sampleReport())
	if err != nil {
		t.Fatal(err)
	}
	out2, err := Write(sampleBundle(), sampleReport())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out1.Archive, out2.Archive) {
		t.Fatal("identical input must produce byte-identical archives")
	}
}

func TestWriteRejectsDuplicateOutputPath(t *testing.T) {
	b := sampleBundle()
	b.Records = append(b.Records, &demux.Record{
		Kind: demux.KindFrame, TrackID: "v0", Rendition: "master", Seq: 0,
		Path: "other/0.png", Payload: []byte("X"),
	})
	if _, err := Write(b, sampleReport()); err == nil {
		t.Fatal("duplicate output path must be rejected")
	}
}
