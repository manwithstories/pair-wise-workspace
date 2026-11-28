// Package manifest builds HLS master, variant and subtitle playlists with
// the Eyevinn m3u8 library and verifies them by re-parsing.
package manifest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Eyevinn/hls-m3u8/m3u8"

	"relaycheck/internal/clock"
)

// Segment is one entry in a media playlist.
type Segment struct {
	URI           string
	Duration      clock.Rational
	Discontinuity bool
	Gap           bool
}

// Variant describes one rendition and its segments.
type Variant struct {
	Name       string
	Bandwidth  uint32
	Resolution string
	FrameRate  float64
	Segments   []Segment
}

// SubsGroup is the subtitle playlist and its group metadata.
type SubsGroup struct {
	GroupID  string
	Name     string
	Language string
	URI      string
	Segments []Segment
}

// SafeURI reports whether uri is a safe relative playlist path: no scheme,
// no absolute path, no parent traversal, no backslashes.
func SafeURI(uri string) bool {
	if uri == "" || strings.HasPrefix(uri, "/") {
		return false
	}
	if strings.Contains(uri, "://") || strings.Contains(uri, "\\") {
		return false
	}
	for _, part := range strings.Split(uri, "/") {
		if part == ".." || part == "" {
			return false
		}
	}
	return true
}

func checkURIs(segs []Segment) error {
	for _, s := range segs {
		if !SafeURI(s.URI) {
			return fmt.Errorf("manifest: unsafe segment URI %q", s.URI)
		}
	}
	return nil
}

func buildMedia(segs []Segment) (*m3u8.MediaPlaylist, error) {
	if err := checkURIs(segs); err != nil {
		return nil, err
	}
	pl, err := m3u8.NewMediaPlaylist(0, uint(len(segs)))
	if err != nil {
		return nil, err
	}
	pl.MediaType = m3u8.VOD
	var maxDur float64
	for _, s := range segs {
		if err := pl.Append(s.URI, s.Duration.Float(), ""); err != nil {
			return nil, err
		}
		if s.Discontinuity {
			if err := pl.SetDiscontinuity(); err != nil {
				return nil, err
			}
		}
		if s.Gap {
			if err := pl.SetGap(); err != nil {
				return nil, err
			}
		}
		if d := s.Duration.Float(); d > maxDur {
			maxDur = d
		}
	}
	pl.TargetDuration = uint(maxDur + 0.5)
	pl.Close()
	return pl, nil
}

// BuildAll builds the master playlist, one media playlist per variant and
// the subtitle playlist, writes them into dir, and returns the bundle for
// round-trip verification.
func BuildAll(dir string, variants []Variant, subs SubsGroup) (*Bundle, error) {
	if !SafeURI(subs.URI) {
		return nil, fmt.Errorf("manifest: unsafe subtitle URI %q", subs.URI)
	}
	b := &Bundle{Dir: dir}

	master := m3u8.NewMasterPlaylist()
	for i, v := range variants {
		if err := checkURIs(v.Segments); err != nil {
			return nil, err
		}
		vp := m3u8.VariantParams{
			Bandwidth:  v.Bandwidth,
			Resolution: v.Resolution,
			FrameRate:  v.FrameRate,
			Codecs:     "avc1.4d401f,mp4a.40.2",
			Subtitles:  subs.GroupID,
		}
		if i == 0 {
			vp.Alternatives = []*m3u8.Alternative{{
				Type:       "SUBTITLES",
				GroupId:    subs.GroupID,
				Name:       subs.Name,
				Language:   subs.Language,
				URI:        subs.URI,
				Default:    true,
				Autoselect: true,
			}}
		}
		master.Append(v.Name+".m3u8", nil, vp)
	}
	if err := writePlaylist(dir, "master.m3u8", master.Encode().Bytes()); err != nil {
		return nil, err
	}
	b.Master = "master.m3u8"

	for _, v := range variants {
		pl, err := buildMedia(v.Segments)
		if err != nil {
			return nil, err
		}
		name := v.Name + ".m3u8"
		if err := writePlaylist(dir, name, pl.Encode().Bytes()); err != nil {
			return nil, err
		}
		b.Media = append(b.Media, MediaFile{Name: name, Segments: v.Segments})
	}

	subPl, err := buildMedia(subs.Segments)
	if err != nil {
		return nil, err
	}
	if err := writePlaylist(dir, subs.URI, subPl.Encode().Bytes()); err != nil {
		return nil, err
	}
	b.Media = append(b.Media, MediaFile{Name: subs.URI, Segments: subs.Segments})
	return b, nil
}

func writePlaylist(dir, name string, data []byte) error {
	if !SafeURI(name) {
		return fmt.Errorf("manifest: unsafe playlist name %q", name)
	}
	return os.WriteFile(filepath.Join(dir, name), data, 0o644)
}
