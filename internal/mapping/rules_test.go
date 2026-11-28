package mapping

import (
	"errors"
	"testing"

	"archivist/internal/demux"
	"archivist/internal/model"
)

func TestValidateRejectsDuplicates(t *testing.T) {
	bad := Config{Tracks: []Track{
		{ID: "v0", Kind: KindVideo, Renditions: []string{"master", "master"}},
	}}
	if err := bad.Validate(); !errors.Is(err, model.ErrDuplicateID) {
		t.Fatalf("dup rendition: %v", err)
	}
	bad2 := Config{Tracks: []Track{{ID: "v0"}, {ID: "v0"}}}
	if err := bad2.Validate(); !errors.Is(err, model.ErrDuplicateID) {
		t.Fatalf("dup track: %v", err)
	}
}

func TestCheckBundleUnknownTrack(t *testing.T) {
	cfg := Config{Tracks: []Track{
		{ID: "v0", Kind: KindVideo, Renditions: []string{"master"}},
	}}
	b := &demux.Bundle{Records: []*demux.Record{
		{Path: "frame/ghost/master/0.png", Kind: demux.KindFrame, TrackID: "ghost", Rendition: "master"},
	}}
	if err := cfg.CheckBundle(b); !errors.Is(err, model.ErrUnknownTrack) {
		t.Fatalf("unknown track not located: %v", err)
	}
	b2 := &demux.Bundle{Records: []*demux.Record{
		{Path: "frame/v0/proxy999/0.png", Kind: demux.KindFrame, TrackID: "v0", Rendition: "proxy999"},
	}}
	if err := cfg.CheckBundle(b2); !errors.Is(err, model.ErrUnknownTrack) {
		t.Fatalf("unknown rendition not located: %v", err)
	}
}

func TestCheckBundleAcceptsValid(t *testing.T) {
	cfg := Config{Tracks: []Track{
		{ID: "v0", Kind: KindVideo, Renditions: []string{"master", "proxy360"}},
		{ID: "a0", Kind: KindAudio},
	}}
	b := &demux.Bundle{Records: []*demux.Record{
		{Kind: demux.KindFrame, TrackID: "v0", Rendition: "master"},
		{Kind: demux.KindFrame, TrackID: "v0", Rendition: "proxy360"},
		{Kind: demux.KindAudio, TrackID: "a0"},
		{Kind: demux.KindParity, TrackID: "v0", Rendition: "master", Window: 0},
		{Kind: demux.KindParity, TrackID: "a0", Rendition: "audio", Window: 0},
	}}
	if err := cfg.CheckBundle(b); err != nil {
		t.Fatalf("valid bundle rejected: %v", err)
	}
	if got := cfg.FramesFor(b, "v0", "master"); len(got) != 1 {
		t.Fatalf("FramesFor = %d", len(got))
	}
}
