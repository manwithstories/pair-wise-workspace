// Package rendition fans a video track out into its master rendition (kept
// byte-for-byte) and derived proxy renditions produced with imaging.
package rendition

import (
	"bytes"
	"fmt"
	"image"

	"github.com/disintegration/imaging"

	"archivist/internal/demux"
	"archivist/internal/model"
)

// ProxySpec names one derived rendition and its target width in pixels.
type ProxySpec struct {
	Name  string
	Width int
}

// ProxyFailure records a frame whose proxy could not be produced; the master
// payload stays untouched in every case.
type ProxyFailure struct {
	TrackID   string
	Rendition string
	Seq       int64
	Err       string
}

// Fanout derives proxy records for one video track.
type Fanout struct {
	TrackID string
	Proxies []ProxySpec
}

// Result holds generated proxy records plus per-frame failures.
type Result struct {
	TrackID  string
	Proxies  []*demux.Record
	Failures []ProxyFailure
}

// Run decodes each master frame once, resizes it for every proxy spec and
// re-encodes as PNG. A decode/encode failure on a proxy is isolated to that
// frame/rendition and never alters the master record.
func (f Fanout) Run(masters []*demux.Record) (*Result, error) {
	if len(masters) == 0 {
		return nil, model.New(model.CodeInvalidInput, "fanout needs at least one master frame")
	}
	out := &Result{TrackID: f.TrackID}
	for _, m := range masters {
		img, err := imaging.Decode(bytes.NewReader(m.Payload), imaging.AutoOrientation(true))
		if err != nil {
			// Even decode failure must not mutate the master; record it once
			// per requested proxy and move on.
			for _, p := range f.Proxies {
				out.Failures = append(out.Failures, ProxyFailure{
					TrackID: f.TrackID, Rendition: p.Name, Seq: m.Seq,
					Err: "decode: " + err.Error(),
				})
			}
			continue
		}
		for _, p := range f.Proxies {
			rec, ferr := f.derive(m, img, p)
			if ferr != nil {
				out.Failures = append(out.Failures, ProxyFailure{
					TrackID: f.TrackID, Rendition: p.Name, Seq: m.Seq,
					Err: ferr.Error(),
				})
				continue
			}
			out.Proxies = append(out.Proxies, rec)
		}
	}
	return out, nil
}

func (f Fanout) derive(m *demux.Record, src image.Image, p ProxySpec) (*demux.Record, error) {
	if p.Width <= 0 {
		return nil, model.New(model.CodeInvalidInput, "proxy width must be positive")
	}
	resized := imaging.Resize(src, p.Width, 0, imaging.Lanczos)
	var buf bytes.Buffer
	if err := imaging.Encode(&buf, resized, imaging.PNG, imaging.PNGCompressionLevel(6)); err != nil {
		return nil, model.Wrap(model.CodeProxy, "proxy encode", err)
	}
	return &demux.Record{
		Path:      fmt.Sprintf("frame/%s/%s/%d.png", f.TrackID, p.Name, m.Seq),
		Kind:      demux.KindFrame,
		TrackID:   f.TrackID,
		Rendition: p.Name,
		Seq:       m.Seq,
		Window:    m.Window,
		PTS:       m.PTS,
		Duration:  m.Duration,
		Payload:   buf.Bytes(),
		Size:      int64(buf.Len()),
	}, nil
}

// AppendProxies attaches generated records to the bundle for later stages.
func AppendProxies(b *demux.Bundle, res *Result) {
	b.Records = append(b.Records, res.Proxies...)
}
