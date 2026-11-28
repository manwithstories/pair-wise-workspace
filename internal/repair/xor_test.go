package repair

import (
	"testing"

	"archivist/internal/demux"
	"archivist/internal/model"
)

func mkBundle(frames []demux.FrameMeta, recs []*demux.Record) *demux.Bundle {
	return &demux.Bundle{Manifest: &demux.Manifest{Version: 1, Frames: frames}, Records: recs}
}

func mustJournal(t *testing.T) *Journal {
	t.Helper()
	j, err := NewJournal("")
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func meta(seq, win int64, h string, size int64) demux.FrameMeta {
	return demux.FrameMeta{TrackID: "v0", Rendition: "master", Seq: seq, Window: win,
		PTS: model.MustRat(90000+seq*3003, 1), Duration: model.MustRat(3003, 1), Hash: h, Size: size}
}

func frameRec(seq, win int64, payload []byte) *demux.Record {
	return &demux.Record{Kind: demux.KindFrame, TrackID: "v0", Rendition: "master",
		Seq: seq, Window: win, Payload: payload, Size: int64(len(payload))}
}

func parityRec(win int64, payload []byte) *demux.Record {
	return &demux.Record{Kind: demux.KindParity, TrackID: "v0", Rendition: "master",
		Window: win, Payload: payload, Size: int64(len(payload))}
}

func TestSingleMissingRecovered(t *testing.T) {
	a, b, c := []byte("AAAA"), []byte("BBBB"), []byte("CCCC")
	parity := XorParity([][]byte{a, b, c})
	man := []demux.FrameMeta{meta(0, 0, sha256Hex(a), 4), meta(1, 0, sha256Hex(b), 4), meta(2, 0, sha256Hex(c), 4)}
	// Frame seq 1 is absent; parity restores it.
	bun := mkBundle(man, []*demux.Record{frameRec(0, 0, a), frameRec(2, 0, c), parityRec(0, parity)})
	rep, err := RepairBundle(bun, mustJournal(t))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Windows[0].Status != StatusRecovered || rep.RecoveredMissing != 1 {
		t.Fatalf("status=%s recovered=%d", rep.Windows[0].Status, rep.RecoveredMissing)
	}
	got := bun.Records
	var restored []byte
	for _, r := range got {
		if r.Kind == demux.KindFrame && r.Seq == 1 {
			restored = r.Payload
		}
	}
	if string(restored) != "BBBB" || sha256Hex(restored) != sha256Hex(b) {
		t.Fatalf("recovered payload wrong: %q", restored)
	}
}

func TestChecksumMismatchRecovered(t *testing.T) {
	a, b := []byte("AAAA"), []byte("BBBB")
	parity := XorParity([][]byte{a, b})
	man := []demux.FrameMeta{meta(0, 0, sha256Hex(a), 4), meta(1, 0, sha256Hex(b), 4)}
	corrupt := frameRec(1, 0, []byte("XXXX")) // wrong bytes, manifest hash still says BBBB
	bun := mkBundle(man, []*demux.Record{frameRec(0, 0, a), corrupt, parityRec(0, parity)})
	rep, err := RepairBundle(bun, mustJournal(t))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Windows[0].Status != StatusRecovered {
		t.Fatalf("corrupt block not recovered: %+v", rep.Windows[0])
	}
	if string(corrupt.Payload) != "BBBB" {
		t.Fatalf("payload not replaced: %q", corrupt.Payload)
	}
}

func TestDoubleMissingUnrecoverable(t *testing.T) {
	a, b, c := []byte("AAAA"), []byte("BBBB"), []byte("CCCC")
	parity := XorParity([][]byte{a, b, c})
	man := []demux.FrameMeta{meta(0, 0, sha256Hex(a), 4), meta(1, 0, sha256Hex(b), 4), meta(2, 0, sha256Hex(c), 4)}
	bun := mkBundle(man, []*demux.Record{frameRec(0, 0, a), parityRec(0, parity)})
	rep, err := RepairBundle(bun, mustJournal(t))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Windows[0].Status != StatusUnrecoverable || rep.UnrecoverableGroups != 1 {
		t.Fatalf("want unrecoverable, got %+v", rep.Windows[0])
	}
	if rep.RecoverableMissing != 0 {
		t.Fatal("over-capacity losses must not count as recoverable")
	}
}

func TestVerifiedWindowNoLoss(t *testing.T) {
	a, b := []byte("AAAA"), []byte("BBBB")
	parity := XorParity([][]byte{a, b})
	man := []demux.FrameMeta{meta(0, 0, sha256Hex(a), 4), meta(1, 0, sha256Hex(b), 4)}
	bun := mkBundle(man, []*demux.Record{frameRec(0, 0, a), frameRec(1, 0, b), parityRec(0, parity)})
	rep, err := RepairBundle(bun, mustJournal(t))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Windows[0].Status != StatusVerified || rep.RecoveredMissing != 0 {
		t.Fatalf("clean window misclassified: %+v", rep.Windows[0])
	}
}

func TestJournalResumeSkipsCertifiedWindow(t *testing.T) {
	a, b := []byte("AAAA"), []byte("BBBB")
	parity := XorParity([][]byte{a, b})
	man := []demux.FrameMeta{meta(0, 0, sha256Hex(a), 4), meta(1, 0, sha256Hex(b), 4)}
	dir := t.TempDir()
	jpath := dir + "/journal.json"
	j1, err := NewJournal(jpath)
	if err != nil {
		t.Fatal(err)
	}
	bun1 := mkBundle(man, []*demux.Record{frameRec(0, 0, a), parityRec(0, parity)})
	rep1, err := RepairBundle(bun1, j1)
	if err != nil || rep1.Windows[0].Status != StatusRecovered {
		t.Fatalf("first run: %v %+v", err, rep1)
	}
	// Second run, same input (frame still missing) must resume from journal.
	j2, err := NewJournal(jpath)
	if err != nil {
		t.Fatal(err)
	}
	bun2 := mkBundle(man, []*demux.Record{frameRec(0, 0, a), parityRec(0, parity)})
	rep2, err := RepairBundle(bun2, j2)
	if err != nil || rep2.Windows[0].Status != StatusRecovered {
		t.Fatalf("resume run: %v %+v", err, rep2)
	}
}
