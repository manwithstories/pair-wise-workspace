package ladder

import (
	"testing"

	"bcastq/internal/avc"
	"bcastq/internal/gop"
	"bcastq/internal/media"
)

var tb = media.Rat{Num: 1000, Den: 1}

func makeRep(name string, n int, syncEvery int) Representation {
	samples := make([]gop.Sample, n)
	reports := map[int]*avc.SampleReport{}
	var expect []avc.SyncExpectation
	for i := 0; i < n; i++ {
		sync := i%syncEvery == 0
		samples[i] = gop.Sample{
			Idx: i, IsSync: sync, HasIDR: sync,
			StartTick: int64(i * 40), EndTick: int64((i + 1) * 40),
			FileStart: int64(i * 100), FileEnd: int64((i + 1) * 100),
		}
		reports[i] = &avc.SampleReport{SampleIdx: i, HasIDR: sync}
		if sync {
			expect = append(expect, avc.SyncExpectation{
				SampleIdx: i, DeclaredIDR: true, FileOffset: int64(i * 100),
				StartTicks: int64(i * 40), EndTicks: int64((i + 1) * 40),
			})
		}
	}
	return Representation{Name: name, Timescale: 1000, Common: tb,
		Samples: samples, AVC: reports, SyncExpect: expect}
}

func TestProcessCleanRep(t *testing.T) {
	r := Process(makeRep("720p", 12, 6))
	if r.Name != "720p" || len(r.Faults) != 0 {
		t.Fatalf("clean rep faults: %v", r.Faults)
	}
	if r.GOP.KeyframeCount != 2 || r.GOP.GopMaxTick != 240 {
		t.Fatalf("gop wrong: %+v", r.GOP)
	}
	if r.FirstPTS != 0 || r.LastPTS != 480 || len(r.SyncTicks) != 2 {
		t.Fatalf("boundary wrong: %+v", r)
	}
}

func TestFaultIsolationAcrossReps(t *testing.T) {
	good := makeRep("good", 12, 6)
	bad := makeRep("bad", 12, 6)
	// 让 bad 档样本 3 的 AVC 核验带 NAL 故障。
	bad.AVC[3] = &avc.SampleReport{
		SampleIdx: 3,
		Faults:    media.Faults{media.NewFault(media.FaultNALLengthInvalid, "boom")},
	}
	results, faults := Run([]Representation{good, bad}, 2)
	if len(faults) != 0 || len(results) != 2 {
		t.Fatalf("run level faults: %v", faults)
	}
	if len(results[0].Faults) != 0 {
		t.Fatalf("good rep must stay clean: %v", results[0].Faults)
	}
	if !results[1].Faults.HasCode(media.FaultNALLengthInvalid) {
		t.Fatalf("bad rep fault missing: %v", results[1].Faults)
	}
	if results[1].GOP.DamagedTick == 0 {
		t.Fatalf("damage not propagated to GOP: %+v", results[1].GOP)
	}
}

func TestConcurrencyLimit(t *testing.T) {
	if _, faults := Run(nil, MaxConcurrency+1); !faults.HasCode(media.FaultLimitExceeded) {
		t.Fatalf("concurrency limit not enforced: %v", faults)
	}
	reps := make([]Representation, MaxConcurrency+1)
	for i := range reps {
		reps[i] = makeRep("r", 4, 2)
	}
	if _, faults := Run(reps, 2); !faults.HasCode(media.FaultLimitExceeded) {
		t.Fatalf("representation count limit not enforced: %v", faults)
	}
}

func TestConcurrentRunsAreOrdered(t *testing.T) {
	reps := make([]Representation, 8)
	for i := range reps {
		reps[i] = makeRep("rep", 6, 3)
	}
	// 并发执行并确认结果顺序与输入一致。
	results, faults := Run(reps, 4)
	if len(faults) != 0 {
		t.Fatal(faults)
	}
	for i, r := range results {
		if r.Name != reps[i].Name || r.SampleCount != 6 {
			t.Fatalf("order mismatch at %d", i)
		}
	}
}
