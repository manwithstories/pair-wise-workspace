package provenance

import (
	"encoding/hex"
	"fmt"

	"metaflow/internal/model"
)

// Hasher folds committed pages into the published output digest
// incrementally. A resume restores the digest of the pages already confirmed
// and continues from there, so the final value equals a full run's.
type Hasher struct {
	d rollingDigest
}

// NewHasher starts an empty digest.
func NewHasher() *Hasher { return &Hasher{} }

// Restore seeds the hasher from a hex digest produced by Digest.
func (h *Hasher) Restore(s string) error {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		return fmt.Errorf("invalid output digest %q", s)
	}
	copy(h.d.h[:], b)
	h.d.set = true
	return nil
}

// AddPage folds one committed page, in canonical event order.
func (h *Hasher) AddPage(page int, evs []model.Event) {
	for _, ev := range evs {
		h.d.add(page, ev)
	}
}

// Digest renders the current value.
func (h *Hasher) Digest() string {
	if !h.d.set {
		return ""
	}
	return hex.EncodeToString(h.d.h[:])
}

// FoldPage returns the digest after folding one more page onto prev.
func FoldPage(prev string, page int, evs []model.Event) (string, error) {
	h := NewHasher()
	if prev != "" {
		if err := h.Restore(prev); err != nil {
			return "", err
		}
	}
	h.AddPage(page, evs)
	return h.Digest(), nil
}
