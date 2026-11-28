package provenance

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"

	"metaflow/internal/index"
	"metaflow/internal/model"
)

func seedIndex(t *testing.T, dir string, n int) {
	t.Helper()
	w, err := index.NewWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		ev := model.Event{
			Record: model.Record{
				TrackID:      1 + i%2,
				Kind:         model.KindEmsg,
				Seq:          int64(i),
				SourceOffset: int64(i * 11),
				SourceEnd:    int64(i*11 + 9),
				Summary:      "e",
			},
			TimeNs:       int64(i) * 1_000_000,
			CorrectionNs: 5,
			AnchorSeg:    i % 3,
		}
		if err := w.Add(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLedgerAppendAndCount(t *testing.T) {
	dir := t.TempDir()
	l, err := Create(dir)
	if err != nil {
		t.Fatal(err)
	}
	ev := model.Event{Record: model.Record{TrackID: 4, Seq: 2, SourceOffset: 100, SourceEnd: 120},
		TimeNs: 55, CorrectionNs: -7, AnchorSeg: 1}
	ev.SourceDigest = sha256.Sum256([]byte("src"))
	if err := l.Append(ev); err != nil {
		t.Fatal(err)
	}
	if err := l.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	n, err := Count(dir)
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, LedgerName))
	if err != nil {
		t.Fatal(err)
	}
	want := `"source_offset":100`
	if !contains(string(data), want) || !contains(string(data), `"anchor_segment":1`) {
		t.Fatalf("ledger bytes=%s", data)
	}
}

func TestOutputDigestStableAndSensitive(t *testing.T) {
	dir := t.TempDir()
	seedIndex(t, dir, 700)
	a, err := OutputDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 64 {
		t.Fatalf("digest=%q", a)
	}
	b, err := OutputDigest(dir)
	if err != nil || a != b {
		t.Fatalf("unstable digest: %s vs %s (%v)", a, b, err)
	}
	// Appending even one more event must change the digest.
	w, err := index.Reopen(dir, mustPages(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Add(model.Event{Record: model.Record{TrackID: 1, Seq: 999, SourceOffset: 1, Summary: "extra"}, TimeNs: 1 << 40}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	c, err := OutputDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c == a {
		t.Fatal("digest did not change after adding an event")
	}
}

func mustPages(t *testing.T, dir string) []index.PageMeta {
	t.Helper()
	p, err := index.ReadEntries(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestChainRoundTrip(t *testing.T) {
	dir := t.TempDir()
	in := Chain{
		ManifestDigest: "m",
		InputDigests:   map[string]string{"1": "a"},
		Pages:          3,
		Events:         12000,
		EventDigest:    "d",
	}
	if err := WriteChain(dir, in); err != nil {
		t.Fatal(err)
	}
	got, err := ReadChain(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Events != 12000 || got.InputDigests["1"] != "a" || got.Pages != 3 {
		t.Fatalf("got %+v", got)
	}
}

func TestEmptyIndexDigestIsDefined(t *testing.T) {
	dir := t.TempDir()
	w, err := index.NewWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	d, err := OutputDigest(dir)
	if err != nil || len(d) != 64 {
		t.Fatalf("d=%q err=%v", d, err)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
