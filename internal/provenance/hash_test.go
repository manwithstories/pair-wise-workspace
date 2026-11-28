package provenance

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"metaflow/internal/model"
)

func mkEvent(i int, t int64) model.Event {
	return model.Event{
		Record: model.Record{TrackID: i%2 + 1, Seq: int64(i), SourceOffset: int64(i), Summary: "s"},
		TimeNs: t,
	}
}

func TestHasherIncrementalEqualsOneShot(t *testing.T) {
	page0 := []model.Event{mkEvent(0, 10), mkEvent(1, 20)}
	page1 := []model.Event{mkEvent(2, 30)}
	h := NewHasher()
	h.AddPage(0, page0)
	h.AddPage(1, page1)
	oneShot := h.Digest()

	first, err := FoldPage("", 0, page0)
	if err != nil {
		t.Fatal(err)
	}
	second, err := FoldPage(first, 1, page1)
	if err != nil {
		t.Fatal(err)
	}
	if second != oneShot {
		t.Fatalf("incremental %s != one-shot %s", second, oneShot)
	}

	// Restore must reproduce the same continuation.
	h2 := NewHasher()
	if err := h2.Restore(first); err != nil {
		t.Fatal(err)
	}
	h2.AddPage(1, page1)
	if h2.Digest() != oneShot {
		t.Fatal("restore + continue diverged")
	}
}

func TestHasherEmptyAndInvalid(t *testing.T) {
	h := NewHasher()
	if h.Digest() != "" {
		t.Fatalf("empty digest=%q", h.Digest())
	}
	if err := h.Restore("not-a-digest"); err == nil {
		t.Fatal("expected error")
	}
	good := sha256.Sum256([]byte("x"))
	if err := h.Restore(hex.EncodeToString(good[:])); err != nil {
		t.Fatal(err)
	}
	if h.Digest() != hex.EncodeToString(good[:]) {
		t.Fatal("restore changed value")
	}
}
