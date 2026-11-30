// Package manifest writes the auditable JSON manifest that records each
// segment, its source packet ranges, processing parameters and quality numbers.
// Writes are atomic: a temporary file is fsynced and renamed into place so a
// checkpoint never advances past a partially written manifest.
package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"archivectl/internal/clock"
	"archivectl/internal/fingerprint"
	"archivectl/internal/media"
	"archivectl/internal/model"
	"archivectl/internal/silence"
)

// Version identifies the manifest schema.
const Version = 1

// SegmentProduct is the final, encoded segment artefact.
type SegmentProduct struct {
	Index        int                       `json:"index"`
	Name         string                    `json:"name"`
	FromUS       int64                     `json:"from_us"`
	ToUS         int64                     `json:"to_us"`
	DurationMS   int64                     `json:"duration_ms"`
	FromVideoIdx int                       `json:"from_video_idx"`
	ToVideoIdx   int                       `json:"to_video_idx"`
	Truncated    bool                      `json:"truncated"`
	TruncReason  string                    `json:"trunc_reason,omitempty"`
	Uncertain    bool                      `json:"uncertain"`
	FirstRecvSeq uint64                    `json:"first_recv_seq"`
	LastRecvSeq  uint64                    `json:"last_recv_seq"`
	RTPRanges    []media.SeqRange          `json:"rtp_ranges,omitempty"`
	Bytes        int64                     `json:"bytes"`
	SHA256       string                    `json:"sha256"`
	BitrateBps   int64                     `json:"bitrate_bps"`
	DuplicateOf  int                       `json:"duplicate_of,omitempty"`
	Deduped      bool                      `json:"deduped"`
	Fingerprint  fingerprint.Fingerprint   `json:"fingerprint"`
	SourceRanges []fingerprint.SourceRange `json:"duplicate_sources,omitempty"`
	Silence      []silence.Silence         `json:"silence,omitempty"`
}

// Quality aggregates the verification numbers printed to the terminal.
type Quality struct {
	BitrateTarget       int64   `json:"bitrate_target"`
	BitrateActual       int64   `json:"bitrate_actual"`
	BitrateDeviationPct float64 `json:"bitrate_deviation_pct"`
	Segments            int     `json:"segments"`
	SilenceMS           int64   `json:"silence_ms"`
	UnknownAudioMS      int64   `json:"unknown_audio_ms"`
	DuplicateCount      int     `json:"duplicate_count"`
	AlignmentErrorMS    int64   `json:"manifest_alignment_error_ms"`
	DurationMS          int64   `json:"duration_ms"`
	AudioFrames         int     `json:"audio_frames"`
	VideoFrames         int     `json:"video_frames"`
}

// PacketRange is a source packet range attributed to a segment.
type PacketRange struct {
	FirstRecv uint64 `json:"first_recv_seq"`
	LastRecv  uint64 `json:"last_recv_seq"`
}

// FaultSummary mirrors the fault log in the manifest.
type FaultSummary struct {
	Counts  map[string]int           `json:"counts"`
	Samples map[string][]model.Fault `json:"samples,omitempty"`
	Status  map[string]string        `json:"status"`
}

// Manifest is the complete audit record.
type Manifest struct {
	Version      int                `json:"version"`
	CreatedAt    string             `json:"created_at"`
	Input        InputInfo          `json:"input"`
	Params       fingerprint.Params `json:"params"`
	Streams      []StreamInfo       `json:"streams"`
	Segments     []SegmentProduct   `json:"segments"`
	Silence      []silence.Silence  `json:"silence"`
	Uncertain    []clock.Interval   `json:"uncertain_intervals"`
	Faults       FaultSummary       `json:"faults"`
	Counters     Counters           `json:"counters"`
	Quality      Quality            `json:"quality"`
	Resumed      bool               `json:"resumed"`
	CommittedIDs []int              `json:"committed_segment_ids"`
}

// InputInfo identifies the source bytes.
type InputInfo struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	Records   int    `json:"records"`
	Truncated bool   `json:"truncated"`
}

// StreamInfo describes a discovered stream.
type StreamInfo struct {
	Kind string `json:"kind"`
	SSRC string `json:"ssrc"`
	Rate int    `json:"rate"`
}

// Counters are the integrity counters surfaced on the terminal.
type Counters struct {
	Received  int `json:"received"`
	Emitted   int `json:"emitted"`
	Dropped   int `json:"dropped"`
	Reordered int `json:"reordered"`
	Duplicate int `json:"duplicate"`
	Late      int `json:"late"`
	Truncated int `json:"truncated"`
	Corrupt   int `json:"corrupt"`
}

// FileName is the manifest file name inside the output directory.
const FileName = "manifest.json"

// HashFile returns the SHA-256 of a file's contents.
func HashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// Encode serialises a manifest deterministically.
func Encode(m *Manifest) ([]byte, error) {
	sort.Slice(m.Segments, func(i, j int) bool { return m.Segments[i].Index < m.Segments[j].Index })
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// WriteAtomically writes the manifest via a synced temporary file and rename.
func WriteAtomically(dir string, m *Manifest) (string, string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	if m.CreatedAt == "" {
		m.CreatedAt = "1970-01-01T00:00:00Z"
	}
	data, err := Encode(m)
	if err != nil {
		return "", "", err
	}
	final := filepath.Join(dir, FileName)
	if err := AtomicWriteFile(final, data); err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(data)
	return final, hex.EncodeToString(sum[:]), nil
}

// AtomicWriteFile writes bytes to path through a synced temp file and rename.
func AtomicWriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	clean := func() { os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		clean()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		clean()
		return err
	}
	if err := tmp.Close(); err != nil {
		clean()
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		clean()
		return err
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// FormatMS renders a duration in whole milliseconds.
func FormatMS(us int64) int64 { return us / 1000 }

// NowStable returns the manifest timestamp source. Callers may pass a fixed
// time to keep repeated runs byte-identical.
func NowStable(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// Summary renders the fields the reviewer checks on the terminal.
func (q Quality) Summary() string {
	return fmt.Sprintf("bitrate_target=%d bitrate_actual=%d bitrate_deviation_pct=%.2f segments=%d silence_ms=%d duplicate_count=%d manifest_alignment_error_ms=%d",
		q.BitrateTarget, q.BitrateActual, q.BitrateDeviationPct, q.Segments, q.SilenceMS, q.DuplicateCount, q.AlignmentErrorMS)
}
