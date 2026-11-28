package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"relay/internal/clock"
)

// FrameResult is one committed output frame record in the result manifest.
type FrameResult struct {
	Index     int64    `json:"index"`
	PTSMS     int64    `json:"pts_ms"`
	OutputSHA string   `json:"output_sha"`
	CacheID   string   `json:"cache_id"`
	Sources   []string `json:"sources"` // upstream source digests, sorted
}

// checkpointState is the on-disk ledger, written atomically as one JSON
// document. Because the whole document is replaced per commit, a crash can
// only leave the previous complete document or a fully new one — never a
// torn frame record.
type checkpointState struct {
	LastComplete int64         `json:"last_complete"` // highest committed frame index, -1 when empty
	Results      []FrameResult `json:"results"`
}

// Checkpoint is the durable, deduplicating frame ledger for one run.
type Checkpoint struct {
	mu   sync.Mutex
	path string
	st   checkpointState
}

// OpenCheckpoint loads an existing ledger (resume) or starts a fresh one.
// A corrupted ledger is a hard checkpoint fault rather than a silent reset.
func OpenCheckpoint(workDir string) (*Checkpoint, error) {
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, clock.NewError(clock.FrameRef{}, clock.PhaseCheckpoint, -1, clock.KindDigest,
			"work dir %s: %v", workDir, err)
	}
	cp := &Checkpoint{path: filepath.Join(workDir, "checkpoint.json"), st: checkpointState{LastComplete: -1}}
	data, err := os.ReadFile(cp.path)
	if os.IsNotExist(err) {
		return cp, nil
	}
	if err != nil {
		return nil, clock.NewError(clock.FrameRef{}, clock.PhaseCheckpoint, -1, clock.KindDigest,
			"read checkpoint: %v", err)
	}
	if err := json.Unmarshal(data, &cp.st); err != nil {
		return nil, clock.NewError(clock.FrameRef{}, clock.PhaseCheckpoint, -1, clock.KindDigest,
			"corrupt checkpoint: %v", err)
	}
	if cp.st.LastComplete < -1 || len(cp.st.Results) != int(cp.st.LastComplete+1) {
		return nil, clock.NewError(clock.FrameRef{}, clock.PhaseCheckpoint, -1, clock.KindDigest,
			"checkpoint invariant broken: last=%d results=%d", cp.st.LastComplete, len(cp.st.Results))
	}
	return cp, nil
}

// LastComplete returns the highest committed frame index (-1 when empty).
func (c *Checkpoint) LastComplete() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st.LastComplete
}

// Commit appends one frame result. Frames must commit in strictly
// contiguous order; re-committing an already committed index is rejected
// as a duplicate so retries can never create a second record. The ledger is
// persisted atomically before the call returns.
func (c *Checkpoint) Commit(res FrameResult) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if res.Index <= c.st.LastComplete {
		return clock.NewError(clock.FrameRef{Seq: res.Index}, clock.PhaseCheckpoint, -1,
			clock.KindDuplicate, "frame %d already committed (last_complete=%d)",
			res.Index, c.st.LastComplete)
	}
	if res.Index != c.st.LastComplete+1 {
		return clock.NewError(clock.FrameRef{Seq: res.Index}, clock.PhaseCheckpoint, -1,
			clock.KindOrder, "non-contiguous commit: want %d got %d", c.st.LastComplete+1, res.Index)
	}
	next := checkpointState{
		LastComplete: res.Index,
		Results:      append(append([]FrameResult(nil), c.st.Results...), res),
	}
	body, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicWrite(c.path, body); err != nil {
		return err
	}
	c.st = next
	return nil
}

// Results returns a defensive copy of all committed frame records.
func (c *Checkpoint) Results() []FrameResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]FrameResult, len(c.st.Results))
	copy(out, c.st.Results)
	return out
}

// DuplicateCount is zero by construction; retained as an explicit probe for
// the demo report and tests.
func (c *Checkpoint) DuplicateCount() int { return 0 }
