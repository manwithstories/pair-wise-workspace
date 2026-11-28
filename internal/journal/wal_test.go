package journal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sha(c byte) string { return strings.Repeat(string(c), 64) }

func rec(stage, state string) Record {
	return Record{
		Stage:  stage,
		State:  state,
		Inputs: []Input{{Name: "src", SHA: sha('a')}},
		Range:  Range{Start: 0, End: 100},
	}
}

func TestAppendAndReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal.jsonl")
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := l.Append(rec("stage", "prepared")); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	l2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	if got := len(l2.Records()); got != 3 {
		t.Fatalf("records=%d want 3", got)
	}
	for i, r := range l2.Records() {
		if r.Seq != i+1 {
			t.Fatalf("seq[%d]=%d", i, r.Seq)
		}
	}
}

func TestSeqContinuesAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal.jsonl")
	l, _ := Open(path)
	l.Append(rec("a", "prepared"))
	l.Append(rec("a", "committed"))
	l.Close()

	l2, _ := Open(path)
	defer l2.Close()
	r, err := l2.Append(rec("b", "prepared"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Seq != 3 {
		t.Fatalf("seq=%d want 3", r.Seq)
	}
}

func TestTornTailIsTruncated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal.jsonl")
	l, _ := Open(path)
	l.Append(rec("a", "committed"))
	l.Close()

	// Simulate an interrupted write: append a half-written JSON line.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString(`{"version":1,"seq":2,"stage":"b","sta`)
	f.Close()

	l2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(l2.Records()); got != 1 {
		t.Fatalf("records=%d want 1 after truncating torn tail", got)
	}
	// The next append must be readable and contiguous.
	if _, err := l2.Append(rec("b", "prepared")); err != nil {
		t.Fatal(err)
	}
	l2.Close()
	l3, _ := Open(path)
	defer l3.Close()
	if got := len(l3.Records()); got != 2 {
		t.Fatalf("records=%d want 2", got)
	}
	if l3.Records()[1].Seq != 2 {
		t.Fatalf("resumed seq=%d want 2", l3.Records()[1].Seq)
	}
}

func TestCorruptSequenceRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal.jsonl")
	// Two well-formed lines whose sequence numbers skip.
	lines := ""
	for _, seq := range []int{1, 5} {
		r := rec("a", "committed")
		r.Version = RecordVersion
		r.Seq = seq
		b, _ := json.Marshal(r)
		lines += string(b) + "\n"
	}
	os.WriteFile(path, []byte(lines), 0o644)
	if _, err := Open(path); err == nil {
		t.Fatal("expected corruption detection")
	}
}

func TestAppendRejectsInvalidRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal.jsonl")
	l, _ := Open(path)
	defer l.Close()
	bad := rec("a", "prepared")
	bad.Inputs[0].SHA = "not-a-hash"
	if _, err := l.Append(bad); err == nil {
		t.Fatal("expected invalid sha rejection")
	}
	bad2 := rec("a", "nonsense")
	if _, err := l.Append(bad2); err == nil {
		t.Fatal("expected invalid state rejection")
	}
	// A rejected append must not consume a sequence number.
	r, err := l.Append(rec("a", "prepared"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Seq != 1 {
		t.Fatalf("seq=%d want 1", r.Seq)
	}
}

func TestLastPreparedAndCommitted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal.jsonl")
	l, _ := Open(path)
	defer l.Close()
	l.Append(rec("scan", "committed"))
	if _, ok := l.LastPrepared(); ok {
		t.Fatal("clean journal must report no prepared record")
	}
	l.Append(rec("restore", "prepared"))
	p, ok := l.LastPrepared()
	if !ok || p.Stage != "restore" {
		t.Fatalf("last prepared=%+v ok=%v", p, ok)
	}
	c, ok := l.LastCommitted()
	if !ok || c.Stage != "scan" {
		t.Fatalf("last committed=%+v ok=%v", c, ok)
	}
}

func TestRollbackToMarksPrepared(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal.jsonl")
	l, _ := Open(path)
	l.Append(rec("scan", "committed"))
	l.Append(rec("restore", "prepared"))
	l.Append(rec("normalize", "prepared"))

	rolled, err := l.RollbackTo(1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rolled) != 2 {
		t.Fatalf("rolled back %d want 2", len(rolled))
	}
	for _, r := range rolled {
		if r.State != "rolled_back" {
			t.Fatalf("state=%q", r.State)
		}
	}
	// The journal is append-only: original records survive alongside the marks.
	if got := len(l.Records()); got != 5 {
		t.Fatalf("records=%d want 5", got)
	}
	if _, ok := l.LastPrepared(); ok {
		t.Fatal("no prepared record should remain after rollback")
	}
}

func TestHashFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.bin")
	os.WriteFile(p, []byte("hello archive"), 0o644)
	h, n, err := HashFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if n != 13 {
		t.Fatalf("bytes=%d want 13", n)
	}
	if len(h) != 64 {
		t.Fatalf("hash=%q", h)
	}
}
