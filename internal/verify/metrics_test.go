package verify

import (
	"testing"
	"time"

	"archivist/internal/demux"
	"archivist/internal/fanin"
	"archivist/internal/model"
	"archivist/internal/repair"
)

func TestRecoveryRateAndMasterMatch(t *testing.T) {
	master := []byte("MASTER")
	b := &demux.Bundle{Records: []*demux.Record{
		{Kind: demux.KindFrame, TrackID: "v0", Rendition: "master", Seq: 0,
			Path: "frame/v0/master/0.png", Payload: master,
			PTS: model.MustRat(90000, 1)},
	}}
	originals := map[string][]byte{"frame/v0/master/0.png": master}
	rep := &repair.Report{RecoverableMissing: 4, RecoveredMissing: 4, UnrecoverableGroups: 1}
	bd := &fanin.Report{AVSyncMaxMs: 0.75}
	m := Compute(Input{Bundle: b, Report: rep, Boundary: bd, Originals: originals})
	if m.LossRecoveryRate != 1.0 {
		t.Fatalf("recovery rate = %v", m.LossRecoveryRate)
	}
	if !m.MasterPayloadMatch || m.UnrecoverableGroups != 1 || m.BoundaryMismatch != 0 {
		t.Fatalf("metrics wrong: %+v", m)
	}
	// Tampered master must flip the flag.
	b.Records[0].Payload = []byte("TAMPER")
	m2 := Compute(Input{Bundle: b, Report: rep, Boundary: bd, Originals: originals})
	if m2.MasterPayloadMatch {
		t.Fatal("tampered master not detected")
	}
}

func TestDigestDeterministic(t *testing.T) {
	b1 := &demux.Bundle{Records: []*demux.Record{
		{Path: "b", Seq: 1, Payload: []byte("X"), PTS: model.MustRat(3, 1)},
		{Path: "a", Seq: 0, Payload: []byte("Y"), PTS: model.MustRat(1, 1)},
	}}
	b2 := &demux.Bundle{Records: []*demux.Record{
		{Path: "a", Seq: 0, Payload: []byte("Y"), PTS: model.MustRat(1, 1)},
		{Path: "b", Seq: 1, Payload: []byte("X"), PTS: model.MustRat(3, 1)},
	}}
	if DigestBundle(b1) != DigestBundle(b2) {
		t.Fatal("record order must not change digest")
	}
}

func TestP95(t *testing.T) {
	var times []StageTime
	for i := 1; i <= 20; i++ {
		times = append(times, StageTime{Stage: "s", Took: time.Duration(i) * time.Millisecond})
	}
	// nearest-rank P95 of 1..20ms -> rank 19 -> 19ms
	got := percentile95(times)
	if got < 18.99 || got > 19.01 {
		t.Fatalf("p95 = %v", got)
	}
}
