// Package checkpoint persists the run state atomically. A checkpoint carries
// the input digest, parameter digest, packet-order boundary and output
// checksums; it is only advanced after the segment and manifest are durably on
// disk so a resume never rewrites a committed segment.
package checkpoint

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"archivectl/internal/manifest"
)

// FileName is the checkpoint file name inside the output directory.
const FileName = "checkpoint.json"

// CommittedSegment records one durably written segment together with the
// manifest product so a resume can rebuild the manifest byte for byte.
type CommittedSegment struct {
	Index   int                     `json:"index"`
	Name    string                  `json:"name"`
	SHA256  string                  `json:"sha256"`
	Bytes   int64                   `json:"bytes"`
	Product manifest.SegmentProduct `json:"product"`
}

// State is the persisted checkpoint.
type State struct {
	Version        int                `json:"version"`
	UpdatedAt      string             `json:"updated_at"`
	InputDigest    string             `json:"input_digest"`
	ParamDigest    string             `json:"param_digest"`
	InputSize      int64              `json:"input_size"`
	LastRecvSeq    uint64             `json:"last_recv_seq"`
	NextSegment    int                `json:"next_segment"`
	Segments       []CommittedSegment `json:"segments"`
	ManifestSHA256 string             `json:"manifest_sha256"`
	Counters       manifest.Counters  `json:"counters"`
	Complete       bool               `json:"complete"`
}

// ErrMismatch reports that the checkpoint belongs to another input or set of
// parameters and therefore cannot be resumed.
var ErrMismatch = errors.New("checkpoint: input or parameters changed")

// Store loads and saves a single checkpoint atomically.
type Store struct {
	dir string
}

// New creates a store rooted at an output directory.
func New(dir string) *Store { return &Store{dir: dir} }

// Path returns the checkpoint file path.
func (s *Store) Path() string { return filepath.Join(s.dir, FileName) }

// Load reads the checkpoint. A missing file returns (nil, nil).
func (s *Store) Load() (*State, error) {
	b, err := os.ReadFile(s.Path())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("checkpoint: corrupt state: %w", err)
	}
	sortSegments(&st)
	return &st, nil
}

func sortSegments(st *State) {
	sort.Slice(st.Segments, func(i, j int) bool { return st.Segments[i].Index < st.Segments[j].Index })
}

// Verify checks that a loaded checkpoint matches the current input and params.
func (st *State) Verify(inputDigest, paramDigest string, inputSize int64) error {
	if st.InputDigest != inputDigest {
		return fmt.Errorf("%w: input digest %s != %s", ErrMismatch, st.InputDigest, inputDigest)
	}
	if st.ParamDigest != paramDigest {
		return fmt.Errorf("%w: parameter digest %s != %s", ErrMismatch, st.ParamDigest, paramDigest)
	}
	if st.InputSize != inputSize {
		return fmt.Errorf("%w: input size %d != %d", ErrMismatch, st.InputSize, inputSize)
	}
	return nil
}

// Save writes the checkpoint atomically.
func (s *Store) Save(st *State) error {
	st.Version = 1
	if st.UpdatedAt == "" {
		st.UpdatedAt = time.Unix(0, 0).UTC().Format(time.RFC3339)
	}
	sortSegments(st)
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return manifest.AtomicWriteFile(s.Path(), append(b, '\n'))
}

// InputDigest hashes the input file contents together with its size.
func InputDigest(path string) (string, int64, error) {
	sum, n, err := manifest.HashFile(path)
	if err != nil {
		return "", 0, err
	}
	h := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", sum, n)))
	return hex.EncodeToString(h[:]), n, nil
}

// AddSegment appends a committed segment and advances the boundary counters.
func (st *State) AddSegment(cs CommittedSegment, lastRecv uint64, nextSegment int) {
	st.Segments = append(st.Segments, cs)
	st.LastRecvSeq = lastRecv
	if nextSegment > st.NextSegment {
		st.NextSegment = nextSegment
	}
}

// Products returns the manifest products of committed segments in order.
func (st *State) Products() []manifest.SegmentProduct {
	out := make([]manifest.SegmentProduct, 0, len(st.Segments))
	for _, s := range st.Segments {
		out = append(out, s.Product)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Index < out[j].Index })
	return out
}

// Has reports whether a segment index is already committed.
func (st *State) Has(index int) bool {
	for _, s := range st.Segments {
		if s.Index == index {
			return true
		}
	}
	return false
}
