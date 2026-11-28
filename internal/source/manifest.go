// Package source loads and validates per-track JSONL manifests plus their
// PNG payloads. Manifest-level faults (path escape, oversized frames,
// duplicate sequence numbers, non-monotonic PTS, invalid time bases) are
// hard errors carrying the unified clock.Error model; per-frame payload
// faults are returned as quarantineable clock.BadCase records.
package source

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"relay/internal/clock"
)

// MaxDimension bounds decoded frame width and height.
const MaxDimension = 4096

// FrameRecord is one JSONL manifest line describing one PNG frame.
type FrameRecord struct {
	Node     string     `json:"node"`
	Track    string     `json:"track"`
	Seq      int64      `json:"seq"`
	PTS      int64      `json:"pts"`
	Timebase clock.Rate `json:"timebase"`
	Width    int        `json:"width"`
	Height   int        `json:"height"`
	Path     string     `json:"path"`
	SHA256   string     `json:"sha256"`
}

// Ref returns the frame locator carried by every unified error.
func (r FrameRecord) Ref() clock.FrameRef {
	return clock.FrameRef{Node: r.Node, Track: r.Track, Seq: r.Seq}
}

// seenTrack tracks per-track sequence and PTS state while scanning.
type seenTrack struct {
	lastPTS int64
	havePTS bool
	seqs    map[int64]string
}

// LoadManifest parses JSONL lines from r and enforces every cross-record
// and record-level rule that does not require touching the PNG bytes.
// root is the directory all frame paths must stay inside.
func LoadManifest(r io.Reader, root string) ([]FrameRecord, error) {
	root = filepath.Clean(root)
	scanner := bufio.NewScanner(r)
	// Frames are small metadata; 1 MiB line cap is ample headroom.
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	state := map[string]*seenTrack{}
	var out []FrameRecord
	lineNo := int64(0)
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec FrameRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return nil, clock.NewError(clock.FrameRef{}, clock.PhaseManifest, lineNo,
				clock.KindDigest, "line %d: invalid JSON: %v", lineNo, err)
		}
		if err := validateRecord(rec, root); err != nil {
			return nil, err
		}
		st := state[rec.Track]
		if st == nil {
			st = &seenTrack{seqs: map[int64]string{}}
			state[rec.Track] = st
		}
		if dig, dup := st.seqs[rec.Seq]; dup {
			kind := clock.KindDuplicate
			reason := "duplicate seq %d with different digest %s != %s"
			if dig == rec.SHA256 {
				reason = "duplicate seq %d with identical digest %s"
			}
			return nil, clock.NewError(rec.Ref(), clock.PhaseManifest, -1, kind, reason, rec.Seq, dig, rec.SHA256)
		}
		st.seqs[rec.Seq] = rec.SHA256
		if st.havePTS {
			if err := clock.CheckOrder(st.lastPTS, rec.PTS, rec.Ref()); err != nil {
				return nil, err
			}
		}
		st.lastPTS = rec.PTS
		st.havePTS = true
		out = append(out, rec)
	}
	if err := scanner.Err(); err != nil {
		return nil, clock.NewError(clock.FrameRef{}, clock.PhaseManifest, lineNo,
			clock.KindDigest, "manifest scan failed: %v", err)
	}
	if len(out) == 0 {
		return nil, clock.NewError(clock.FrameRef{}, clock.PhaseManifest, -1,
			clock.KindMissing, "manifest contains no records")
	}
	return out, nil
}

func validateRecord(rec FrameRecord, root string) error {
	ref := rec.Ref()
	if rec.Node == "" || rec.Track == "" {
		return clock.NewError(ref, clock.PhaseManifest, -1, clock.KindPath,
			"node and track must be non-empty")
	}
	if !rec.Timebase.Valid() {
		return clock.NewError(ref, clock.PhaseManifest, -1, clock.KindTimebase,
			"timebase %d/%d is not a positive rational", rec.Timebase.Num, rec.Timebase.Den)
	}
	if rec.PTS < 0 || rec.Seq < 0 {
		return clock.NewError(ref, clock.PhaseManifest, -1, clock.KindOrder,
			"negative pts=%d or seq=%d", rec.PTS, rec.Seq)
	}
	if rec.Width <= 0 || rec.Height <= 0 || rec.Width > MaxDimension || rec.Height > MaxDimension {
		return clock.NewError(ref, clock.PhaseManifest, -1, clock.KindSize,
			"dimensions %dx%d out of range 1..%d", rec.Width, rec.Height, MaxDimension)
	}
	if len(rec.SHA256) != 64 || !isHex(rec.SHA256) {
		return clock.NewError(ref, clock.PhaseManifest, -1, clock.KindDigest,
			"sha256 must be 64 hex chars, got %q", rec.SHA256)
	}
	if rec.Path == "" {
		return clock.NewError(ref, clock.PhaseManifest, -1, clock.KindPath, "empty frame path")
	}
	if filepath.IsAbs(rec.Path) {
		return clock.NewError(ref, clock.PhaseManifest, -1, clock.KindPath,
			"absolute path not allowed: %s", rec.Path)
	}
	clean := filepath.Clean(rec.Path)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return clock.NewError(ref, clock.PhaseManifest, -1, clock.KindPath,
			"path escapes frame root: %s", rec.Path)
	}
	joined := filepath.Clean(filepath.Join(root, clean))
	if !strings.HasPrefix(joined+string(filepath.Separator), root+string(filepath.Separator)) && joined != root {
		return clock.NewError(ref, clock.PhaseManifest, -1, clock.KindPath,
			"resolved path %s escapes root %s", joined, root)
	}
	return nil
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// Resolve maps a validated relative frame path to its absolute on-disk
// location inside root.
func Resolve(root, rel string) string {
	return filepath.Clean(filepath.Join(filepath.Clean(root), filepath.Clean(rel)))
}

// String renders a record compactly for terminal diagnostics.
func (r FrameRecord) String() string {
	return fmt.Sprintf("%s/%s#%d pts=%d", r.Node, r.Track, r.Seq, r.PTS)
}
