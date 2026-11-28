// Package catalog loads and validates copy manifests.
//
// A manifest is the archival index of the preservation set: it names each
// copy, its format, its authorised sample range, its expected block-level
// SHA-256 digests and any conflicting metadata claims.  The manifest is data
// written by a human long ago, so nothing here is trusted: every field is
// range-checked and every internal contradiction is surfaced rather than
// smoothed over.
package catalog

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/clearliu/archivectl/internal/fault"
)

// MaxManifestBytes bounds the manifest read so a corrupt or hostile file
// cannot exhaust memory before any audio is touched.
const MaxManifestBytes = 8 << 20 // 8 MiB

// Manifest is the top-level copy catalogue.
type Manifest struct {
	// Version must be 1.
	Version int `json:"version"`
	// Project is the human label for the preservation set.
	Project string `json:"project"`
	// Layout is the channel layout that the target profile must map onto.
	Layout LayoutClaim `json:"layout"`
	// Target is the delivery profile the archive is restored to.
	Target Target `json:"target"`
	// Copies lists every preserved copy, primary first by convention.
	Copies []Copy `json:"copies"`
	// ColorTags records the picture-linked colour labels claimed by copies.
	ColorTags []ColorTag `json:"color_tags,omitempty"`
}

// LayoutClaim is a channel-layout assertion.  A claim without a recognised
// channel map is deliberately allowed so reconcile can refuse to guess.
type LayoutClaim struct {
	Name     string `json:"name"`
	Channels int    `json:"channels"`
	// Map assigns channel index -> role.  Roles are free strings such as
	// "L","R","C","LFE","Ls","Rs".
	Map map[string]string `json:"map,omitempty"`
}

// Target is the delivery profile.
type Target struct {
	Name       string `json:"name"`
	SampleRate uint32 `json:"sample_rate"`
	BitDepth   int    `json:"bit_depth"`
	Channels   int    `json:"channels"`
	Layout     string `json:"layout"`
}

// Copy is one preserved copy on disk.
type Copy struct {
	// ID is unique across the manifest and used in every log line.
	ID string `json:"id"`
	// Path is resolved relative to the manifest's directory.
	Path string `json:"path"`
	// Role is "primary" or "backup".
	Role string `json:"role"`
	// SHA256 is the expected digest of the whole file, lower-case hex.
	SHA256 string `json:"sha256,omitempty"`
	// Range is the source sample range this copy is responsible for.
	Range FrameRange `json:"range"`
	// Frames, when non-zero, is the copy's declared length in frames.
	Frames int64 `json:"frames,omitempty"`
	// ChunkSize is the block granularity the digests below were taken at.
	ChunkSize int64 `json:"chunk_size"`
	// Chunks carries per-block digests in ascending source frame order.
	Chunks []ChunkDigest `json:"chunks,omitempty"`
	// Channels and SampleRate are format claims; nil means "trust the file".
	Channels   *int    `json:"channels,omitempty"`
	SampleRate *uint32 `json:"sample_rate,omitempty"`
	// Layout is the copy's own layout claim, possibly contradicting manifest.Layout.
	Layout *LayoutClaim `json:"layout,omitempty"`
	// Note is free text shown in summaries.
	Note string `json:"note,omitempty"`
}

// FrameRange is a half-open range of source sample frames.
type FrameRange struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

// Len returns the number of frames in the range.
func (r FrameRange) Len() int64 { return r.End - r.Start }

// Contains reports whether i is inside [Start,End).
func (r FrameRange) Contains(i int64) bool { return i >= r.Start && i < r.End }

// ChunkDigest is one expected checksum block.  Start is the absolute source
// frame index of the first frame in the block; SHA256 covers the block's raw
// interleaved PCM bytes.
type ChunkDigest struct {
	Start  int64  `json:"start"`
	Frames int64  `json:"frames"`
	SHA256 string `json:"sha256"`
}

// ColorTag is a picture-linked colour label claimed for a copy's channel.
// Picture tags are metadata about a linked image, never audio semantics.
type ColorTag struct {
	Copy    string `json:"copy"`
	Channel int    `json:"channel"`
	Label   string `json:"label"`
	// Note optionally explains the claim.
	Note string `json:"note,omitempty"`
}

// Load reads and validates the manifest at path.  Relative copy paths are
// resolved against the manifest directory and stored back into Copy.Path so
// later stages do not need to know where the manifest lived.
func Load(path string) (*Manifest, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, fault.New(fault.KindFormat, "catalog", fmt.Sprintf("stat manifest %s: %v", path, err))
	}
	if st.Size() > MaxManifestBytes {
		return nil, fault.Formatf("catalog", "manifest %s is %d bytes, limit %d", path, st.Size(), MaxManifestBytes)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fault.New(fault.KindFormat, "catalog", fmt.Sprintf("read manifest %s: %v", path, err))
	}
	var m Manifest
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fault.Formatf("catalog", "parse manifest %s: %v", path, err)
	}
	base := filepath.Dir(path)
	for i := range m.Copies {
		p := m.Copies[i].Path
		if p != "" && !filepath.IsAbs(p) {
			m.Copies[i].Path = filepath.Join(base, p)
		}
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Find returns the copy with the given ID.
func (m *Manifest) Find(id string) (Copy, bool) {
	for _, c := range m.Copies {
		if c.ID == id {
			return c, true
		}
	}
	return Copy{}, false
}

// CopyIDs returns the manifest copy IDs in declaration order.
func (m *Manifest) CopyIDs() []string {
	out := make([]string, len(m.Copies))
	for i, c := range m.Copies {
		out[i] = c.ID
	}
	return out
}

// Validate enforces every cross-field invariant.  It is safe to call on a
// manifest built in memory by tests.
func (m *Manifest) Validate() error {
	if m.Version != 1 {
		return fault.Formatf("catalog", "unsupported manifest version %d (want 1)", m.Version)
	}
	if err := m.Target.validate(); err != nil {
		return err
	}
	if len(m.Copies) == 0 {
		return fault.Formatf("catalog", "manifest lists no copies")
	}
	seen := map[string]bool{}
	primary := 0
	// union of declared ranges, for coverage reporting only -- gaps are legal
	// because a missing backup is a recoverable condition, not a parse error.
	for i, c := range m.Copies {
		where := fmt.Sprintf("copies[%d] (%s)", i, c.ID)
		if c.ID == "" {
			return fault.Formatf("catalog", "%s: empty id", where)
		}
		if seen[c.ID] {
			return fault.Formatf("catalog", "duplicate copy id %q", c.ID)
		}
		seen[c.ID] = true
		if c.Path == "" {
			return fault.Formatf("catalog", "%s: empty path", where)
		}
		switch c.Role {
		case "primary":
			primary++
		case "backup":
		default:
			return fault.Formatf("catalog", "%s: role %q must be primary or backup", where, c.Role)
		}
		if err := c.Range.Validate(); err != nil {
			return fault.Formatf("catalog", "%s: %v", where, err)
		}
		if c.Frames != 0 && c.Frames != c.Range.Len() {
			return fault.Formatf("catalog", "%s: frames %d disagrees with range length %d", where, c.Frames, c.Range.Len())
		}
		if c.ChunkSize < 0 {
			return fault.Formatf("catalog", "%s: negative chunk_size", where)
		}
		if c.ChunkSize > 0 {
			if err := validateChunks(c); err != nil {
				return fault.Formatf("catalog", "%s: %v", where, err)
			}
		}
		if c.Channels != nil && (*c.Channels < 1 || *c.Channels > 8) {
			return fault.Formatf("catalog", "%s: channel count %d outside 1..8", where, *c.Channels)
		}
	}
	if primary != 1 {
		return fault.Formatf("catalog", "manifest must have exactly one primary copy, found %d", primary)
	}
	// Colour tags must reference real copies and channels.
	for i, t := range m.ColorTags {
		c, ok := m.Find(t.Copy)
		if !ok {
			return fault.Formatf("catalog", "color_tags[%d]: unknown copy %q", i, t.Copy)
		}
		maxCh := 8
		if c.Channels != nil {
			maxCh = *c.Channels
		}
		if t.Channel < 0 || t.Channel >= maxCh {
			return fault.Formatf("catalog", "color_tags[%d]: channel %d outside 0..%d", i, t.Channel, maxCh-1)
		}
		if strings.TrimSpace(t.Label) == "" {
			return fault.Formatf("catalog", "color_tags[%d]: empty label", i)
		}
	}
	return nil
}

func (t Target) validate() error {
	if t.Name == "" {
		return fault.Formatf("catalog", "target.name is required")
	}
	if t.SampleRate == 0 || t.SampleRate > 384000 {
		return fault.Formatf("catalog", "target.sample_rate %d invalid", t.SampleRate)
	}
	if t.BitDepth != 16 && t.BitDepth != 24 && t.BitDepth != 32 {
		return fault.Formatf("catalog", "target.bit_depth %d invalid", t.BitDepth)
	}
	if t.Channels < 1 || t.Channels > 8 {
		return fault.Formatf("catalog", "target.channels %d outside 1..8", t.Channels)
	}
	return nil
}

// Validate enforces a non-negative, non-empty frame range.
func (r FrameRange) Validate() error {
	if r.Start < 0 {
		return fmt.Errorf("range start %d is negative", r.Start)
	}
	if r.End <= r.Start {
		return fmt.Errorf("range [%d,%d) is empty", r.Start, r.End)
	}
	return nil
}

func validateChunks(c Copy) error {
	prevEnd := c.Range.Start
	for i, ch := range c.Chunks {
		if ch.Start != prevEnd {
			return fmt.Errorf("chunks[%d] starts at %d, expected %d (blocks must tile the range)", i, ch.Start, prevEnd)
		}
		if ch.Frames <= 0 {
			return fmt.Errorf("chunks[%d] has non-positive frame count %d", i, ch.Frames)
		}
		if len(ch.SHA256) != 64 || !isHex(ch.SHA256) {
			return fmt.Errorf("chunks[%d] sha256 %q is not 64 lower-case hex digits", i, ch.SHA256)
		}
		prevEnd += ch.Frames
	}
	if prevEnd != c.Range.End {
		return fmt.Errorf("chunks cover [%d,%d) but range ends at %d", c.Range.Start, prevEnd, c.Range.End)
	}
	return nil
}

func isHex(s string) bool {
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// SortCopies orders copies deterministically: primary first, then backup,
// then by ID.  Callers use this before emitting listings so re-runs are stable.
func (m *Manifest) SortCopies() {
	sort.SliceStable(m.Copies, func(i, j int) bool {
		ri, rj := roleRank(m.Copies[i].Role), roleRank(m.Copies[j].Role)
		if ri != rj {
			return ri < rj
		}
		return m.Copies[i].ID < m.Copies[j].ID
	})
}

func roleRank(r string) int {
	if r == "primary" {
		return 0
	}
	return 1
}
