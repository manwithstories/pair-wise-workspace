package manifest

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"

	"github.com/Eyevinn/hls-m3u8/m3u8"
)

// Bundle records the playlists written by BuildAll for round-trip checks.
type Bundle struct {
	Dir    string
	Master string
	Media  []MediaFile
}

// MediaFile is one written media playlist and its expected segments.
type MediaFile struct {
	Name     string
	Segments []Segment
}

// durationTolerance covers the EXTINF decimal precision on re-parse.
const durationTolerance = 0.0006

// Roundtrip re-parses every playlist in the bundle and verifies structure:
// variant count and URIs for the master; segment count, URIs, durations and
// discontinuity/gap flags for media playlists. It returns the number of
// playlists that verified and the total.
func (b *Bundle) Roundtrip() (ok, total int, errs []error) {
	total = 1 + len(b.Media)
	if err := b.verifyMaster(); err != nil {
		errs = append(errs, err)
	} else {
		ok++
	}
	for _, mf := range b.Media {
		if err := verifyMedia(filepath.Join(b.Dir, mf.Name), mf.Segments); err != nil {
			errs = append(errs, err)
		} else {
			ok++
		}
	}
	return ok, total, errs
}

func (b *Bundle) verifyMaster() error {
	data, err := os.ReadFile(filepath.Join(b.Dir, b.Master))
	if err != nil {
		return err
	}
	pl, listType, err := m3u8.DecodeFrom(bytes.NewReader(data), true)
	if err != nil {
		return fmt.Errorf("master decode: %w", err)
	}
	if listType != m3u8.MASTER {
		return fmt.Errorf("master: wrong list type %v", listType)
	}
	mp := pl.(*m3u8.MasterPlaylist)
	if len(mp.Variants) != len(b.Media)-1 {
		return fmt.Errorf("master: %d variants, want %d", len(mp.Variants), len(b.Media)-1)
	}
	for _, v := range mp.Variants {
		if !SafeURI(v.URI) {
			return fmt.Errorf("master: unsafe variant URI %q", v.URI)
		}
	}
	return nil
}

func verifyMedia(path string, want []Segment) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	pl, listType, err := m3u8.DecodeFrom(bytes.NewReader(data), true)
	if err != nil {
		return fmt.Errorf("%s decode: %w", path, err)
	}
	if listType != m3u8.MEDIA {
		return fmt.Errorf("%s: wrong list type %v", path, listType)
	}
	mp := pl.(*m3u8.MediaPlaylist)
	got := mp.Segments
	n := 0
	for _, s := range got {
		if s != nil {
			n++
		}
	}
	if n != len(want) {
		return fmt.Errorf("%s: %d segments, want %d", path, n, len(want))
	}
	i := 0
	for _, s := range got {
		if s == nil {
			continue
		}
		w := want[i]
		if s.URI != w.URI {
			return fmt.Errorf("%s seg %d: URI %q, want %q", path, i, s.URI, w.URI)
		}
		if math.Abs(s.Duration-w.Duration.Float()) > durationTolerance {
			return fmt.Errorf("%s seg %d: duration %f, want %f", path, i, s.Duration, w.Duration.Float())
		}
		if s.Discontinuity != w.Discontinuity {
			return fmt.Errorf("%s seg %d: discontinuity=%v, want %v", path, i, s.Discontinuity, w.Discontinuity)
		}
		if s.Gap != w.Gap {
			return fmt.Errorf("%s seg %d: gap=%v, want %v", path, i, s.Gap, w.Gap)
		}
		i++
	}
	return nil
}
