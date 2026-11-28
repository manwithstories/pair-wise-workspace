// Package adapter decodes versioned sequence manifests into the unified media
// frame model. Each manifest version registers a Decoder; unknown versions
// fail with a deterministic unknown_version fault.
package adapter

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"archivecheck/internal/media"
)

// Manifest is the version-neutral result of decoding one manifest file.
type Manifest struct {
	Version  string           `json:"version"`
	Timebase media.Timebase   `json:"timebase"`
	Width    int              `json:"width"`
	Height   int              `json:"height"`
	Track    string           `json:"track"`
	Frames   []media.FrameRef `json:"frames"`
	Manifest string           `json:"manifest"`
	Checksum string           `json:"checksum"`
}

// Decoder parses one manifest version. raw is the full document; the shared
// envelope has already provided version, timebase and dimensions.
type Decoder func(raw []byte, env Envelope, manifestName string) (Manifest, error)

// Envelope is the common prefix every manifest version must carry.
type Envelope struct {
	Version        string `json:"version"`
	TicksPerSecond int64  `json:"ticks_per_second"`
	Width          int    `json:"width"`
	Height         int    `json:"height"`
}

// Registry maps manifest version strings to decoders. It is safe for
// concurrent reads after construction.
type Registry struct {
	decoders map[string]Decoder
}

func NewRegistry() *Registry { return &Registry{decoders: map[string]Decoder{}} }

// Register installs a decoder, rejecting duplicates and empty names.
func (r *Registry) Register(version string, d Decoder) error {
	if version == "" || d == nil {
		return media.NewFault(media.FaultInvalidManifest, media.StageAdapter, "empty decoder registration")
	}
	if _, exists := r.decoders[version]; exists {
		return media.NewFault(media.FaultInvalidManifest, media.StageAdapter,
			"decoder %q already registered", version)
	}
	r.decoders[version] = d
	return nil
}

// Versions lists registered versions in sorted order.
func (r *Registry) Versions() []string {
	out := make([]string, 0, len(r.decoders))
	for v := range r.decoders {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// DecodeRoute peeks at the "version" field and dispatches. A missing or
// unregistered version is an unrecoverable adapter fault; malformed JSON is a
// recoverable invalid_manifest fault carrying the manifest source.
func (r *Registry) DecodeRoute(raw []byte, manifestName string) (Manifest, error) {
	var head struct {
		Version string `json:"version"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&head); err != nil {
		return Manifest{}, media.NewFault(media.FaultInvalidManifest, media.StageAdapter,
			"manifest is not valid JSON").WithSource(manifestName).WithRecoverable(true).WithError(err)
	}
	if strings.TrimSpace(head.Version) == "" {
		return Manifest{}, media.NewFault(media.FaultUnknownVersion, media.StageAdapter,
			"manifest has no version").WithSource(manifestName)
	}
	d, ok := r.decoders[head.Version]
	if !ok {
		return Manifest{}, media.NewFault(media.FaultUnknownVersion, media.StageAdapter,
			"version %q not registered (known: %s)", head.Version,
			strings.Join(r.Versions(), ",")).WithSource(manifestName)
	}
	var env Envelope
	// Manifest documents are JSONL: only the first record is the envelope.
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&env); err != nil {
		return Manifest{}, media.NewFault(media.FaultInvalidManifest, media.StageAdapter,
			"manifest envelope invalid").WithSource(manifestName).WithRecoverable(true).WithError(err)
	}
	if _, err := media.NewTimebase(env.TicksPerSecond); err != nil {
		return Manifest{}, rebrand(err, manifestName)
	}
	if err := media.CheckDimensions(env.Width, env.Height); err != nil {
		return Manifest{}, rebrand(err, manifestName)
	}
	m, err := d(raw, env, manifestName)
	if err != nil {
		return Manifest{}, err
	}
	if m.Version == "" {
		m.Version = head.Version
	}
	if m.Version != head.Version {
		return Manifest{}, media.NewFault(media.FaultInvalidManifest, media.StageAdapter,
			"decoder returned version %q for envelope %q", m.Version, head.Version).WithSource(manifestName)
	}
	m.Manifest = manifestName
	m.Checksum = media.SHA256Bytes(raw)
	return m, nil
}

// ReadManifest reads at most limit bytes from r and routes it.
func (r *Registry) ReadManifest(rd io.Reader, limit int64, manifestName string) (Manifest, error) {
	raw, err := io.ReadAll(io.LimitReader(rd, limit+1))
	if err != nil {
		return Manifest{}, media.NewFault(media.FaultUnrecoverableIO, media.StageAdapter,
			"read manifest").WithSource(manifestName).WithError(err)
	}
	if int64(len(raw)) > limit {
		return Manifest{}, media.NewFault(media.FaultFrameTooLarge, media.StageAdapter,
			"manifest exceeds %d bytes", limit).WithSource(manifestName)
	}
	return r.DecodeRoute(raw, manifestName)
}

// Rebrand retags a fault raised inside the media core as an adapter-stage
// fault, keeping code, context and recoverability. Decoders call it when a
// shared validator fails on manifest data.
func Rebrand(err error, source string) error { return rebrand(err, source) }

func rebrand(err error, source string) error {
	f, ok := media.AsFault(err)
	if !ok {
		return err
	}
	f.Stage = media.StageAdapter
	if source != "" {
		f.Source = source
	}
	return f
}

// Helpers shared by version decoders.

// CheckSorted enforces strictly increasing (frame, timestamp) pairs within a
// track and reports the offending entry with full context.
func CheckSorted(track string, frames []media.FrameRef) error {
	seen := map[int]bool{}
	var prevNs int64
	for i := range frames {
		fr := frames[i]
		if fr.Track != track {
			return media.NewFault(media.FaultInvalidManifest, media.StageAdapter,
				"frame belongs to track %q, manifest track is %q", fr.Track, track).
				WithSource(fr.Source)
		}
		if seen[fr.Sequence] {
			return media.NewFault(media.FaultDuplicateSequence, media.StageAdapter,
				"sequence %d repeated", fr.Sequence).WithTrack(track).WithFrame(fr.Sequence).WithSource(fr.Source)
		}
		seen[fr.Sequence] = true
		if i > 0 {
			if ferr := media.CheckTimestamp(track, fr.Sequence, prevNs, fr.TimestampNs); ferr != nil {
				return ferr.WithSource(fr.Source)
			}
		}
		prevNs = fr.TimestampNs
	}
	return nil
}

// FormatFault renders an error uniformly for CLI output.
func FormatFault(err error) string {
	if err == nil {
		return ""
	}
	var f *media.Fault
	if errors.As(err, &f) {
		return f.Error()
	}
	return fmt.Sprintf("archivecheck: %v", err)
}
