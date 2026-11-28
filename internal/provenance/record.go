// Package provenance records the full lineage of every pipeline run:
// input digests and byte ranges, cache and recovery decisions, per-stage
// status, and output digests. Each record is independently hashable and can
// be verified without re-running the pipeline.
package provenance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"time"

	"mediasync/internal/cache"
	"mediasync/internal/model"
)

// SchemaVersion changes with the record format.
const SchemaVersion = 1

// Decision kinds for recovery / cache handling.
const (
	DecisionComputed  = "computed"
	DecisionCacheHit  = "cache_hit"
	DecisionCacheMiss = "cache_miss"
	DecisionInvalidated = "cache_invalidated"
	DecisionResumed   = "resumed"
	DecisionFresh     = "fresh"
	DecisionRolledBack = "rolled_back"
	DecisionInterrupted = "interrupted"
)

// InputRef identifies one source track and where its records came from.
type InputRef struct {
	Material      string           `json:"material"`
	Track         string           `json:"track"`
	SourceHash    string           `json:"source_hash"`
	OriginID      string           `json:"origin_id"`
	ParserVersion string           `json:"parser_version"`
	TimebaseCfg   string           `json:"timebase_cfg"`
	Bytes         int64            `json:"bytes"`
	Ranges        []model.ByteRange `json:"ranges,omitempty"`
}

// StageRecord captures the outcome and digest of one pipeline stage.
type StageRecord struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	OutputHash string `json:"output_hash,omitempty"`
	StartedAt  int64  `json:"started_at"`
	EndedAt    int64  `json:"ended_at"`
	Note       string `json:"note,omitempty"`
}

// Record is the complete lineage document for one run.
type Record struct {
	Schema       int           `json:"schema"`
	RunID        string        `json:"run_id"`
	StartedAt    int64         `json:"started_at"`
	EndedAt      int64         `json:"ended_at"`
	Inputs       []InputRef    `json:"inputs"`
	Decisions    []string      `json:"decisions"`
	Stages       []StageRecord `json:"stages"`
	Outputs      map[string]string `json:"outputs"`
	RecoveryNote string        `json:"recovery_note,omitempty"`
	Digest       string        `json:"digest"`
}

// New starts an empty record with the run id and start timestamp.
func New(runID string) *Record {
	now := time.Now().UnixMilli()
	return &Record{
		Schema:    SchemaVersion,
		RunID:     runID,
		StartedAt: now,
		Inputs:    []InputRef{},
		Decisions: []string{},
		Stages:    []StageRecord{},
		Outputs:   map[string]string{},
	}
}

// AddInput appends a source reference, merging ranges for the same track.
func (r *Record) AddInput(ref InputRef) {
	for i := range r.Inputs {
		if r.Inputs[i].Material == ref.Material && r.Inputs[i].Track == ref.Track {
			r.Inputs[i].Ranges = append(r.Inputs[i].Ranges, ref.Ranges...)
			return
		}
	}
	r.Inputs = append(r.Inputs, ref)
}

// Decision records one cache/recovery decision.
func (r *Record) Decision(d string) {
	r.Decisions = append(r.Decisions, d)
}

// AddStage appends a stage outcome.
func (r *Record) AddStage(s StageRecord) {
	r.Stages = append(r.Stages, s)
}

// SetOutput stores the digest of one named output file.
func (r *Record) SetOutput(name, hash string) {
	r.Outputs[name] = hash
}

// Finalize stamps the end time, computes the canonical digest, and returns
// the record for persistence.
func (r *Record) Finalize() *Record {
	r.EndedAt = time.Now().UnixMilli()
	r.Digest = r.ComputeDigest()
	return r
}

// ComputeDigest hashes every lineage field except the stored Digest itself,
// so the value can be independently recomputed and compared.
func (r *Record) ComputeDigest() string {
	copy := *r
	copy.Digest = ""
	raw, err := json.Marshal(copy)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Write persists the record as pretty JSON at path.
func (r *Record) Write(path string) error {
	r.Finalize()
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

// Load reads a record from path.
func Load(path string) (*Record, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// Verify recomputes the digest and checks every input source hash still
// matches the bytes currently on disk. A mismatch returns a structured
// source-hash error; callers map it to exit code 4.
func (r *Record) Verify(readFile func(string) ([]byte, error)) error {
	if r.ComputeDigest() != r.Digest {
		return model.NewError(model.ErrCodeHashMismatch, "", "", "provenance digest mismatch")
	}
	for _, in := range r.Inputs {
		data, err := readFile(in.Material)
		if err != nil {
			return model.NewError(model.ErrCodeHashMismatch, in.Material, in.Track,
				"source no longer readable: "+err.Error())
		}
		if cache.HashBytes(data) != in.SourceHash {
			return model.ByteError(model.ErrCodeHashMismatch, in.Material, in.Track,
				-1, 0, "source content changed since provenance was recorded")
		}
	}
	return nil
}
