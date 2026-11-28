package fault

import (
	"sync"
	"testing"
)

func TestAddAssignsStableIDsAndSentinels(t *testing.T) {
	var l Log
	r := l.Add(New(CodeCRC, SeverityQuarantined, "metadata", "bad frame"))
	if r.ID != "F0001" {
		t.Fatalf("unexpected id %q", r.ID)
	}
	if r.Seq != -1 || r.ByteOffset != -1 {
		t.Fatalf("sentinels not applied: %+v", r)
	}
	r2 := l.Add(New(CodeIndexGap, SeverityRecovered, "source", "missing"))
	if r2.ID != "F0002" {
		t.Fatalf("unexpected id %q", r2.ID)
	}
}

func TestTraceFollowsRecordAcrossStages(t *testing.T) {
	var l Log
	r := l.Add(New(CodeIndexGap, SeverityRecovered, "source", "page missing"))
	l.Trace(r.ID, TracePoint{Stage: "align", Msg: "boundary withheld"})
	got := l.Snapshot()[0]
	if len(got.Trace) != 1 || got.Trace[0].Stage != "align" {
		t.Fatalf("trace lost: %+v", got.Trace)
	}
}

func TestSnapshotSortedAndFiltering(t *testing.T) {
	var l Log
	l.Add(New(CodeTruncated, SeverityQuarantined, "metadata", "x"))
	l.Add(New(CodeBoundarySkew, SeverityBlocking, "align", "y"))
	l.Add(New(CodeIndexGap, SeverityRecovered, "source", "z"))
	if !l.HasCode(CodeIndexGap) {
		t.Fatal("HasCode false negative")
	}
	if l.HasCode(CodeCRC) {
		t.Fatal("HasCode false positive")
	}
	b := l.Blocking()
	if len(b) != 1 || b[0].Code != CodeBoundarySkew {
		t.Fatalf("blocking filter wrong: %+v", b)
	}
	if ids := l.Snapshot(); ids[0].ID != "F0001" || ids[2].ID != "F0003" {
		t.Fatalf("snapshot ordering wrong: %s %s", ids[0].ID, ids[2].ID)
	}
}

func TestConcurrentAdd(t *testing.T) {
	var l Log
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				l.Add(New(CodeCRC, SeverityRecovered, "metadata", "x"))
			}
		}()
	}
	wg.Wait()
	if len(l.Snapshot()) != 800 {
		t.Fatalf("lost records under concurrency: %d", len(l.Snapshot()))
	}
}
