// Package sequence implements the version-1 sequence manifest: a JSON header
// line followed by one JSON object per frame, describing a single track's
// images on disk as PNG or JPEG files.
package sequence

import (
	"bufio"
	"bytes"
	"encoding/json"
	"image"
	"io"
	"os"

	"archivecheck/internal/adapter"
	"archivecheck/internal/media"
)

// Version is the manifest version this package handles.
const Version = "sequence/v1"

// MaxManifestBytes caps a manifest document parsed by this decoder.
const MaxManifestBytes int64 = 1 << 20

// MaxEncodedFrameBytes caps one encoded PNG/JPEG file.
const MaxEncodedFrameBytes int64 = 8 << 20

// header is the first JSONL record.
type header struct {
	Version        string `json:"version"`
	Track          string `json:"track"`
	TicksPerSecond int64  `json:"ticks_per_second"`
	Width          int    `json:"width"`
	Height         int    `json:"height"`
}

// record is one frame line. Width/Height may be omitted to inherit the header.
type record struct {
	Sequence    int    `json:"sequence"`
	TimestampNs *int64 `json:"timestamp_ns"`
	Timestamp   *int64 `json:"timestamp"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	SHA256      string `json:"sha256"`
	Source      string `json:"source"`
}

// Register installs the v1 decoder into reg.
func Register(reg *adapter.Registry) error {
	return reg.Register(Version, decode)
}

func decode(raw []byte, env adapter.Envelope, manifestName string) (adapter.Manifest, error) {
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), int(MaxManifestBytes))

	if !sc.Scan() {
		return adapter.Manifest{}, media.NewFault(media.FaultInvalidManifest, media.StageAdapter,
			"manifest has no header line").WithSource(manifestName).WithRecoverable(true)
	}
	var h header
	if err := json.Unmarshal(sc.Bytes(), &h); err != nil {
		return adapter.Manifest{}, media.NewFault(media.FaultInvalidManifest, media.StageAdapter,
			"header line is not valid JSON").WithSource(manifestName).WithRecoverable(true).WithError(err)
	}
	if h.Version != Version {
		return adapter.Manifest{}, media.NewFault(media.FaultUnknownVersion, media.StageAdapter,
			"header version %q is not %q", h.Version, Version).WithSource(manifestName)
	}
	if h.TicksPerSecond != env.TicksPerSecond || h.Width != env.Width || h.Height != env.Height {
		return adapter.Manifest{}, media.NewFault(media.FaultInvalidManifest, media.StageAdapter,
			"header disagrees with envelope").WithSource(manifestName).WithRecoverable(true)
	}
	tb, err := media.NewTimebase(h.TicksPerSecond)
	if err != nil {
		return adapter.Manifest{}, adapter.Rebrand(err, manifestName)
	}
	if err := media.CheckDimensions(h.Width, h.Height); err != nil {
		return adapter.Manifest{}, adapter.Rebrand(err, manifestName)
	}
	if h.Track == "" {
		return adapter.Manifest{}, media.NewFault(media.FaultInvalidManifest, media.StageAdapter,
			"header has empty track").WithSource(manifestName).WithRecoverable(true)
	}

	m := adapter.Manifest{Version: Version, Timebase: tb, Track: h.Track, Width: h.Width, Height: h.Height}
	line := 1
	for sc.Scan() {
		line++
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var rec record
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			return adapter.Manifest{}, media.NewFault(media.FaultInvalidManifest, media.StageAdapter,
				"line %d is not valid JSON", line).WithTrack(h.Track).WithSource(manifestName).WithRecoverable(true).WithError(err)
		}
		fr, ferr := rec.toFrame(h, tb)
		if ferr != nil {
			if f, ok := media.AsFault(ferr); ok {
				f.WithTrack(h.Track).WithSource(manifestName)
			}
			return adapter.Manifest{}, adapter.Rebrand(ferr, manifestName)
		}
		m.Frames = append(m.Frames, fr)
	}
	if err := sc.Err(); err != nil {
		return adapter.Manifest{}, media.NewFault(media.FaultInvalidManifest, media.StageAdapter,
			"scan manifest").WithSource(manifestName).WithRecoverable(true).WithError(err)
	}
	if len(m.Frames) == 0 {
		return adapter.Manifest{}, media.NewFault(media.FaultInvalidManifest, media.StageAdapter,
			"manifest declares no frames").WithSource(manifestName).WithRecoverable(true)
	}
	if err := adapter.CheckStructure(h.Track, m.Frames); err != nil {
		return adapter.Manifest{}, err
	}
	return m, nil
}

func (r record) toFrame(h header, tb media.Timebase) (media.FrameRef, error) {
	ticks := r.Timestamp
	if ticks == nil {
		ticks = r.TimestampNs // tolerate the field name but treat as ticks for v1
	}
	if ticks == nil {
		return media.FrameRef{}, media.NewFault(media.FaultInvalidManifest, media.StageAdapter,
			"frame %d has no timestamp", r.Sequence).WithFrame(r.Sequence).WithRecoverable(true)
	}
	ns, err := tb.TicksToNs(*ticks)
	if err != nil {
		// A single frame whose tick count overflows can be isolated and
		// skipped, so mark it recoverable before it reaches the timeline.
		f := err.(*media.Fault).WithFrame(r.Sequence).WithRecoverable(true)
		return media.FrameRef{}, adapter.Rebrand(f, "")
	}
	w, hgt := r.Width, r.Height
	if w == 0 {
		w = h.Width
	}
	if hgt == 0 {
		hgt = h.Height
	}
	fr := media.FrameRef{
		Track:       h.Track,
		Sequence:    r.Sequence,
		TimestampNs: ns,
		Width:       w,
		Height:      hgt,
		SHA256:      r.SHA256,
		Source:      r.Source,
	}
	if err := fr.Validate(); err != nil {
		return media.FrameRef{}, adapter.Rebrand(err, "")
	}
	return fr, nil
}

// OpenManifest reads a sequence/v1 manifest from a file under root.
func OpenManifest(root, rel string, reg *adapter.Registry) (adapter.Manifest, error) {
	if err := media.SafeRelativePath(rel); err != nil {
		return adapter.Manifest{}, err
	}
	f, err := os.Open(join(root, rel))
	if err != nil {
		return adapter.Manifest{}, media.NewFault(media.FaultUnrecoverableIO, media.StageAdapter,
			"open manifest").WithSource(rel).WithError(err)
	}
	defer f.Close()
	return reg.ReadManifest(f, MaxManifestBytes, rel)
}

// LoadFrame decodes the image for fr from root, enforcing the byte limit and
// verifying the frame's SHA-256 against the decoded-encoded PNG identity only
// when the manifest records the raw file digest. v1 records the encoded file
// digest, so we hash the raw bytes and compare.
func LoadFrame(root string, fr media.FrameRef) (image.Image, error) {
	if err := fr.Validate(); err != nil {
		return nil, err
	}
	raw, err := readLimited(root, fr.Source, MaxEncodedFrameBytes)
	if err != nil {
		return nil, err
	}
	got := media.SHA256Bytes(raw)
	if got != fr.SHA256 {
		return nil, media.NewFault(media.FaultHashMismatch, media.StageAdapter,
			"digest %s does not match manifest %s", got, fr.SHA256).
			WithTrack(fr.Track).WithFrame(fr.Sequence).WithSource(fr.Source).
			WithSpan(fr.TimestampNs, fr.TimestampNs).WithRecoverable(true)
	}
	img, err := media.DecodeLimited(bytes.NewReader(raw), MaxEncodedFrameBytes, fr.Source, fr.Sequence)
	if err != nil {
		if f, ok := media.AsFault(err); ok {
			f.WithTrack(fr.Track).WithSpan(fr.TimestampNs, fr.TimestampNs)
		}
		return nil, err
	}
	b := img.Bounds()
	if b.Dx() != fr.Width || b.Dy() != fr.Height {
		return nil, media.NewFault(media.FaultDimensionMismatch, media.StageAdapter,
			"image is %dx%d, manifest says %dx%d", b.Dx(), b.Dy(), fr.Width, fr.Height).
			WithTrack(fr.Track).WithFrame(fr.Sequence).WithSource(fr.Source).
			WithSpan(fr.TimestampNs, fr.TimestampNs).WithRecoverable(true)
	}
	return img, nil
}

func readLimited(root, rel string, limit int64) ([]byte, error) {
	if err := media.SafeRelativePath(rel); err != nil {
		return nil, err
	}
	f, err := os.Open(join(root, rel))
	if err != nil {
		return nil, media.NewFault(media.FaultUnrecoverableIO, media.StageAdapter,
			"open frame").WithSource(rel).WithError(err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, media.NewFault(media.FaultUnrecoverableIO, media.StageAdapter,
			"read frame").WithSource(rel).WithError(err)
	}
	if int64(len(b)) > limit {
		return nil, media.NewFault(media.FaultFrameTooLarge, media.StageAdapter,
			"encoded frame exceeds %d bytes", limit).WithSource(rel)
	}
	return b, nil
}
