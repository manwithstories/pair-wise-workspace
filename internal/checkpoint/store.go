// Package checkpoint persists crash-safe progress bound to the manifest and
// input digests, so a resumed run can replay only unconfirmed pages.
package checkpoint

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"metaflow/internal/index"
	"metaflow/internal/model"
)

// Name is the checkpoint file inside the work directory.
const Name = "checkpoint.json"

// File is the persisted state.
type File struct {
	Version        int               `json:"version"`
	ManifestDigest string            `json:"manifest_sha256"`
	InputDigests   map[string]string `json:"input_sha256"`
	Pages          []index.PageMeta  `json:"pages"`
	// EventDigest is a rolling digest over every confirmed event, used to
	// compare resumed output with a full run.
	EventDigest string `json:"event_digest"`
	// Rejected lists tracks that failed calibration; publishing is blocked
	// while this is non-empty.
	Rejected []int `json:"rejected_tracks,omitempty"`
}

// Store reads and writes the checkpoint atomically.
type Store struct {
	dir string
}

// New returns a store rooted at the work directory.
func New(dir string) *Store { return &Store{dir: dir} }

func (s *Store) path() string { return filepath.Join(s.dir, Name) }

// Load reads the checkpoint. It returns (nil, nil) when none exists.
func (s *Store) Load() (*File, error) {
	data, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, model.WrapError(0, model.StageCheckpoint, model.CodeInputIO, "read checkpoint", err)
	}
	var f File
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, model.WrapError(0, model.StageCheckpoint, model.CodeInvalidManifest, "decode checkpoint", err)
	}
	return &f, nil
}

// Verify binds a loaded checkpoint to the current manifest and inputs.
func Verify(f *File, manifestDigest string, inputs map[int]string) error {
	if f.ManifestDigest != manifestDigest {
		return model.NewError(0, model.StageCheckpoint, model.CodeCheckpointDigest,
			"manifest digest changed since checkpoint")
	}
	if len(f.InputDigests) != len(inputs) {
		return model.NewError(0, model.StageCheckpoint, model.CodeCheckpointDigest,
			"input set changed since checkpoint")
	}
	for id, want := range inputs {
		if f.InputDigests[itoa(id)] != want {
			return model.NewError(id, model.StageCheckpoint, model.CodeCheckpointDigest,
				"input digest changed since checkpoint")
		}
	}
	return nil
}

// Save writes the checkpoint atomically: temp file, fsync, rename.
func (s *Store) Save(f *File) error {
	if f.Version == 0 {
		f.Version = 1
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return model.WrapError(0, model.StageCheckpoint, model.CodeInputIO, "encode checkpoint", err)
	}
	data = append(data, '\n')
	tmp := s.path() + ".tmp"
	fh, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return model.WrapError(0, model.StageCheckpoint, model.CodeInputIO, "open checkpoint", err)
	}
	if _, err := fh.Write(data); err != nil {
		fh.Close()
		return model.WrapError(0, model.StageCheckpoint, model.CodeInputIO, "write checkpoint", err)
	}
	if err := fh.Sync(); err != nil {
		fh.Close()
		return model.WrapError(0, model.StageCheckpoint, model.CodeInputIO, "sync checkpoint", err)
	}
	if err := fh.Close(); err != nil {
		return model.WrapError(0, model.StageCheckpoint, model.CodeInputIO, "close checkpoint", err)
	}
	if err := os.Rename(tmp, s.path()); err != nil {
		return model.WrapError(0, model.StageCheckpoint, model.CodeInputIO, "commit checkpoint", err)
	}
	return nil
}

// Remove deletes the checkpoint, if any.
func (s *Store) Remove() error {
	err := os.Remove(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// HexDigest renders a SHA-256 digest.
func HexDigest(h [32]byte) string { return hex.EncodeToString(h[:]) }

// ParseDigest decodes a hex SHA-256 digest.
func ParseDigest(s string) ([32]byte, error) {
	var h [32]byte
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		return h, errors.New("invalid sha256 digest")
	}
	copy(h[:], b)
	return h, nil
}

// DigestOf computes the SHA-256 of a byte slice as hex.
func DigestOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
