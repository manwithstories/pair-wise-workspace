package index

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"metaflow/internal/model"
)

func makeEvent(i int, t int64) model.Event {
	return model.Event{
		Record: model.Record{
			TrackID:      i%3 + 1,
			Kind:         model.KindCue,
			Seq:          int64(i),
			SourceOffset: int64(i * 7),
			SourceEnd:    int64(i*7 + 5),
			Summary:      fmt.Sprintf("event %d", i),
		},
		TimeNs:       t,
		CorrectionNs: t - int64(i),
		AnchorSeg:    i % 2,
	}
}

func TestWriteAndQueryExactTime(t *testing.T) {
	dir := t.TempDir()
	w, err := NewWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 600; i++ {
		ev := makeEvent(i, int64(i/3)*1_000_000)
		if err := w.Add(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if w.Count() != 600 {
		t.Fatalf("count=%d", w.Count())
	}
	pages := w.Pages()
	if len(pages) != 3 || pages[0].Count != PageSize || pages[2].Count != 88 {
		t.Fatalf("pages=%+v", pages)
	}
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if r.Count() != 600 {
		t.Fatalf("reader count=%d", r.Count())
	}
	got, err := r.At(50 * 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("At returned %d events", len(got))
	}
	for _, ev := range got {
		if ev.TimeNs != 50*1_000_000 {
			t.Fatalf("time=%d", ev.TimeNs)
		}
	}
	for i := 1; i < len(got); i++ {
		if !less(got[i-1], got[i]) {
			t.Fatalf("result not in canonical order: %+v", got)
		}
	}
}

func TestCanonicalOrderIndependentOfArrival(t *testing.T) {
	build := func(order []int) [32]byte {
		dir := t.TempDir()
		w, err := NewWriter(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range order {
			if err := w.Add(makeEvent(i, int64(1000-i))); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, PagesDirName, "000000.pages"))
		if err != nil {
			t.Fatal(err)
		}
		return sha256.Sum256(data)
	}
	a := build([]int{0, 1, 2, 3, 4, 5, 6, 7})
	rev := make([]int, 8)
	for i := range rev {
		rev[i] = 7 - i
	}
	b := build(rev)
	if a != b {
		t.Fatal("page bytes depend on arrival order")
	}
}

func TestRangeAcrossPages(t *testing.T) {
	dir := t.TempDir()
	w, _ := NewWriter(dir)
	for i := 0; i < 1000; i++ {
		_ = w.Add(makeEvent(i, int64(i)*1_000_000))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, _ := Open(dir)
	defer r.Close()
	got, err := r.Range(250_000_000, 259_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 10 {
		t.Fatalf("got %d", len(got))
	}
	if got[0].TimeNs != 250_000_000 || got[9].TimeNs != 259_000_000 {
		t.Fatalf("bounds %d..%d", got[0].TimeNs, got[9].TimeNs)
	}
}

func TestChecksumCorruptionDetected(t *testing.T) {
	dir := t.TempDir()
	w, _ := NewWriter(dir)
	for i := 0; i < 10; i++ {
		_ = w.Add(makeEvent(i, int64(i)))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, PagesDirName, "000000.pages")
	data, _ := os.ReadFile(path)
	data[pageHeader+3] ^= 0xff
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	_, err = r.At(1)
	var me *model.MediaError
	if !errors.As(err, &me) || me.Code != model.CodeInvalidIndex {
		t.Fatalf("err=%v", err)
	}
}

func TestResumeAppendDropsTornTail(t *testing.T) {
	dir := t.TempDir()
	w, _ := NewWriter(dir)
	for i := 0; i < 300; i++ {
		_ = w.Add(makeEvent(i, int64(i)))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	committed := w.Pages()
	if len(committed) != 2 {
		t.Fatalf("pages=%d", len(committed))
	}
	// Simulate a torn write past the last committed page.
	path := filepath.Join(dir, PagesDirName, "000000.pages")
	f, _ := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	_, _ = f.Write([]byte("garbage-tail"))
	_ = f.Close()

	w2, err := Reopen(dir, committed[:1]) // pretend page 1 was not confirmed
	if err != nil {
		t.Fatal(err)
	}
	for i := 256; i < 300; i++ {
		_ = w2.Add(makeEvent(i, int64(i)))
	}
	if err := w2.Close(); err != nil {
		t.Fatal(err)
	}
	r, _ := Open(dir)
	defer r.Close()
	if r.Count() != 300 {
		t.Fatalf("count=%d", r.Count())
	}
	got, err := r.Range(0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 300 {
		t.Fatalf("query=%d", len(got))
	}
}

func TestEntriesRoundTrip(t *testing.T) {
	dir := t.TempDir()
	w, _ := NewWriter(dir)
	_ = w.Add(makeEvent(0, 5))
	_ = w.Close()
	pages, err := ReadEntries(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 1 || pages[0].FirstTime != 5 || pages[0].Count != 1 {
		t.Fatalf("pages=%+v", pages)
	}
	h := sha256.Sum256([]byte("x"))
	if hex.EncodeToString(h[:]) == "" {
		t.Fatal("unreachable")
	}
}
