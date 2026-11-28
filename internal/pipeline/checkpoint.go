package pipeline

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"pairflow/internal/fault"
	"pairflow/internal/render"
)

// CheckpointVersion is bumped whenever the on-disk schema changes.
const CheckpointVersion = 2

// FrameDigest is the per-frame artifact identity kept in the checkpoint.
type FrameDigest struct {
	Index       int    `json:"index"`
	FrameNumber int64  `json:"frame_number"`
	PTS         int64  `json:"pts_ticks"`
	SHA256      string `json:"sha256"`
	Bytes       int    `json:"bytes"`
	ActiveCues  int    `json:"active_cues"`
	Empty       bool   `json:"empty"`
	ClipPixels  int    `json:"clip_pixels"`
	Changed     int    `json:"changed_pixels"`
}

// Checkpoint is the atomic, resumable record of a partially delivered run.
type Checkpoint struct {
	Version      int           `json:"version"`
	TickRate     int64         `json:"tick_rate"`
	FPS          string        `json:"fps"`
	SourceDigest string        `json:"source_digest"`
	TimelineLen  int64         `json:"timeline_duration_ticks"`
	TotalFrames  int           `json:"total_frames"`
	NextFrame    int           `json:"next_frame"`
	NextPTS      int64         `json:"next_pts_ticks"`
	Frames       []FrameDigest `json:"frames"`
	PeakBuffer   int           `json:"peak_buffer_bytes"`
	Interrupted  bool          `json:"interrupted"`
	Checksum     string        `json:"checksum"`
}

// Seal sorts the frame digests and computes the self-checksum over the
// payload with the checksum field left blank.
func (c *Checkpoint) Seal() {
	c.Frames = sortDigests(c.Frames)
	raw, err := json.Marshal(c.payload())
	if err != nil {
		panic("pipeline: checkpoint marshal: " + err.Error())
	}
	c.Checksum = render.Sum(raw)
}

// payload is the checksummed subset: everything except the checksum itself.
func (c *Checkpoint) payload() *Checkpoint {
	p := *c
	p.Checksum = ""
	return &p
}

// Verify recomputes the checksum and reports whether the checkpoint is
// internally consistent. A truncated file fails at JSON decode instead; a
// bit-flipped field fails here.
func (c *Checkpoint) Verify() error {
	c.Frames = sortDigests(c.Frames)
	raw, err := json.Marshal(c.payload())
	if err != nil {
		return err
	}
	if render.Sum(raw) != c.Checksum {
		return fmt.Errorf("checkpoint checksum mismatch")
	}
	return nil
}

func sortDigests(d []FrameDigest) []FrameDigest {
	out := make([]FrameDigest, len(d))
	copy(out, d)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Index < out[j].Index })
	return out
}

// ErrCheckpointCorrupt marks a checkpoint that fails its integrity checks
// and must be quarantined rather than used.
var ErrCheckpointCorrupt = errors.New("pipeline: checkpoint corrupt")

// SaveCheckpoint writes the checkpoint atomically: a temp file is fsynced,
// then renamed over the destination, so a crash never leaves a half-written
// checkpoint in place.
func SaveCheckpoint(dir string, c *Checkpoint) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fault.New(fault.StageCheckpoint, "E_CKPT_DIR", dir, 0, "",
			"cannot create checkpoint directory: %v", err)
	}
	c.Seal()
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fault.New(fault.StageCheckpoint, "E_CKPT_ENCODE", dir, int64(c.NextFrame), "",
			"encode checkpoint: %v", err)
	}
	raw = append(raw, '\n')
	path := filepath.Join(dir, "checkpoint.json")
	tmp, err := os.CreateTemp(dir, "checkpoint-*.tmp")
	if err != nil {
		return fault.New(fault.StageCheckpoint, "E_CKPT_TEMP", path, int64(c.NextFrame), "",
			"create temp: %v", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return fault.New(fault.StageCheckpoint, "E_CKPT_WRITE", path, int64(c.NextFrame), "",
			"write temp: %v", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fault.New(fault.StageCheckpoint, "E_CKPT_SYNC", path, int64(c.NextFrame), "",
			"fsync temp: %v", err)
	}
	if err := tmp.Close(); err != nil {
		return fault.New(fault.StageCheckpoint, "E_CKPT_CLOSE", path, int64(c.NextFrame), "",
			"close temp: %v", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fault.New(fault.StageCheckpoint, "E_CKPT_RENAME", path, int64(c.NextFrame), "",
			"rename temp: %v", err)
	}
	// fsync the directory so the rename itself is durable.
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// LoadCheckpoint reads and verifies a checkpoint. A truncated file yields
// ErrCheckpointCorrupt; the caller isolates it and rebuilds.
func LoadCheckpoint(dir string) (*Checkpoint, error) {
	path := filepath.Join(dir, "checkpoint.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fault.New(fault.StageCheckpoint, "E_CKPT_READ", path, 0, "",
			"read checkpoint: %v", err)
	}
	var c Checkpoint
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCheckpointCorrupt, err)
	}
	if c.Version != CheckpointVersion {
		return nil, fmt.Errorf("%w: version %d, want %d", ErrCheckpointCorrupt, c.Version, CheckpointVersion)
	}
	if err := c.Verify(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCheckpointCorrupt, err)
	}
	if c.NextFrame < 0 || c.NextFrame > len(c.Frames) {
		return nil, fmt.Errorf("%w: next frame %d outside %d digests", ErrCheckpointCorrupt, c.NextFrame, len(c.Frames))
	}
	for i, f := range c.Frames {
		if f.Index != i {
			return nil, fmt.Errorf("%w: frame digest gap at %d", ErrCheckpointCorrupt, i)
		}
	}
	return &c, nil
}

// Quarantine moves a corrupt checkpoint aside under a timestamped name and
// reports the new path. The original is never deleted, so recovery evidence
// is preserved.
func Quarantine(dir string) (string, error) {
	src := filepath.Join(dir, "checkpoint.json")
	dst := filepath.Join(dir, fmt.Sprintf("checkpoint.corrupt-%d.json", time.Now().UnixNano()))
	if err := os.Rename(src, dst); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fault.New(fault.StageCheckpoint, "E_CKPT_QUARANTINE", src, 0, "",
			"quarantine: %v", err)
	}
	return dst, nil
}

// Exists reports whether a checkpoint file is present.
func Exists(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "checkpoint.json"))
	return err == nil
}

// Remove deletes a checkpoint after a successful complete run and tidies
// the now-empty directory so a completed delivery leaves no resumable state.
func Remove(dir string) error {
	if err := os.Remove(filepath.Join(dir, "checkpoint.json")); err != nil && !os.IsNotExist(err) {
		return err
	}
	if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 {
		os.Remove(dir)
	}
	return nil
}
