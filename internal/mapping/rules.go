// Package mapping validates the explicit track and rendition configuration
// against the archive contents and resolves every record to a declared track.
package mapping

import (
	"fmt"

	"archivist/internal/demux"
	"archivist/internal/model"
)

// Kind of a declared track.
type Kind int

const (
	KindVideo Kind = iota
	KindAudio
)

// Track is one declared archive track.
type Track struct {
	ID         string
	Kind       Kind
	Renditions []string // ordered, e.g. ["master", "proxy360", "proxy180"]
}

// Config is the full explicit mapping for one package.
type Config struct {
	Tracks []Track
}

// Validate rejects duplicate track ids and empty/duplicate rendition names.
func (c Config) Validate() error {
	seen := map[string]struct{}{}
	for _, t := range c.Tracks {
		if t.ID == "" {
			return model.New(model.CodeInvalidInput, "track with empty id")
		}
		if _, ok := seen[t.ID]; ok {
			return model.WithField(model.Wrap(model.CodeDuplicateID, "track id declared twice", nil),
				"track", t.ID)
		}
		seen[t.ID] = struct{}{}
		rends := map[string]struct{}{}
		for _, r := range t.Renditions {
			if r == "" {
				return model.WithField(model.New(model.CodeInvalidInput, "empty rendition name"),
					"track", t.ID)
			}
			if _, ok := rends[r]; ok {
				return model.WithFields(model.Wrap(model.CodeDuplicateID, "rendition declared twice", nil),
					"track", t.ID, "rendition", r)
			}
			rends[r] = struct{}{}
		}
	}
	return nil
}

// CheckBundle locates every unknown track id or undeclared rendition and
// returns the first fault with precise coordinates.
func (c Config) CheckBundle(b *demux.Bundle) error {
	if err := c.Validate(); err != nil {
		return err
	}
	tracks := map[string]Track{}
	for _, t := range c.Tracks {
		tracks[t.ID] = t
	}
	for _, r := range b.Records {
		if r.Kind == demux.KindManifest || r.Kind == demux.KindSidecar {
			continue
		}
		t, ok := tracks[r.TrackID]
		if !ok {
			return model.WithFields(model.Wrap(model.CodeUnknownTrack, "record references undeclared track", nil),
				"track", r.TrackID, "path", r.Path)
		}
		switch r.Kind {
		case demux.KindFrame:
			if t.Kind != KindVideo {
				return model.WithFields(model.New(model.CodeInvalidInput, "frame on non-video track"),
					"track", r.TrackID)
			}
			if !contains(t.Renditions, r.Rendition) {
				return model.WithFields(model.Wrap(model.CodeUnknownTrack, "undeclared rendition", nil),
					"track", r.TrackID, "rendition", r.Rendition)
			}
		case demux.KindAudio:
			if t.Kind != KindAudio {
				return model.WithFields(model.New(model.CodeInvalidInput, "audio block on non-audio track"),
					"track", r.TrackID)
			}
		case demux.KindParity:
			if t.Kind == KindAudio && r.Rendition != "audio" {
				return model.WithFields(model.New(model.CodeInvalidInput, "audio parity uses rendition marker 'audio'"),
					"track", r.TrackID, "rendition", r.Rendition)
			}
			if t.Kind == KindVideo && !contains(t.Renditions, r.Rendition) {
				return model.WithFields(model.Wrap(model.CodeUnknownTrack, "parity for undeclared rendition", nil),
					"track", r.TrackID, "rendition", r.Rendition)
			}
		}
	}
	return nil
}

// FramesFor returns the frame records belonging to one track/rendition.
func (c Config) FramesFor(b *demux.Bundle, trackID, rendition string) []*demux.Record {
	var out []*demux.Record
	for _, r := range b.Records {
		if r.Kind == demux.KindFrame && r.TrackID == trackID && r.Rendition == rendition {
			out = append(out, r)
		}
	}
	return out
}

// AudioFor returns the audio block records for one track.
func (c Config) AudioFor(b *demux.Bundle, trackID string) []*demux.Record {
	var out []*demux.Record
	for _, r := range b.Records {
		if r.Kind == demux.KindAudio && r.TrackID == trackID {
			out = append(out, r)
		}
	}
	return out
}

// ParityFor returns the parity block for a window (empty rendition = audio).
func (c Config) ParityFor(b *demux.Bundle, trackID, rendition string, window int64) *demux.Record {
	for _, r := range b.Records {
		if r.Kind == demux.KindParity && r.TrackID == trackID &&
			r.Rendition == rendition && r.Window == window {
			return r
		}
	}
	return nil
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// String renders the mapping for terminal diagnostics.
func (c Config) String() string {
	s := ""
	for _, t := range c.Tracks {
		kind := "video"
		if t.Kind == KindAudio {
			kind = "audio"
		}
		s += fmt.Sprintf("  - %s track=%s renditions=%v\n", kind, t.ID, t.Renditions)
	}
	return s
}
