package isobmff

import "testing"

func TestSampleRangesClean(t *testing.T) {
	res := walkBytes(t, buildFixture(cleanSpec()))
	tk := res.VideoTrack()
	faults, ranges := tk.BuildSampleRanges(res.Mdats, DefaultLimits)
	if len(faults) != 0 {
		t.Fatalf("range faults: %v", faults)
	}
	if len(ranges) != 12 {
		t.Fatalf("ranges=%d want 12", len(ranges))
	}
	m := res.Mdats[0]
	for i, r := range ranges {
		if r.Start < m.PayloadStart || r.End > m.PayloadEnd {
			t.Fatalf("sample %d range %+v outside mdat %+v", i, r, m)
		}
		if i > 0 && r.Start != ranges[i-1].End {
			t.Fatalf("non-contiguous ranges at %d", i)
		}
	}
}

func TestSttsCountOutOfBounds(t *testing.T) {
	spec := cleanSpec()
	spec.badSttsCount = true
	res := walkBytes(t, buildFixture(spec))
	tk := res.VideoTrack()
	if _, ranges := tk.BuildSampleRanges(res.Mdats, DefaultLimits); len(ranges) != 12 {
		t.Fatalf("ranges should still build")
	}
	_, faults := tk.BuildTimeline()
	if !faults.HasCode("SAMPLE_COUNT_OOB") {
		t.Fatalf("expected SAMPLE_COUNT_OOB, got %v", faults.Codes())
	}
}

func TestSampleOffsetOutOfMdat(t *testing.T) {
	b := buildFixture(cleanSpec())
	res := walkBytes(t, b)
	tk := res.VideoTrack()
	tk.Stco.ChunkOffset[0] = uint32(len(b) + 100)
	faults, _ := tk.BuildSampleRanges(res.Mdats, DefaultLimits)
	if !faults.HasCode("SAMPLE_OFFSET_OOB") {
		t.Fatalf("expected offset fault, got %v", faults.Codes())
	}
	if faults[0].FileOffset != int64(len(b)+100) {
		t.Fatalf("offset not reported: %+v", faults[0])
	}
}

func TestCo64Rebuild(t *testing.T) {
	spec := cleanSpec()
	spec.useCo64 = true
	res := walkBytes(t, buildFixture(spec))
	tk := res.VideoTrack()
	if tk.Co64 == nil {
		t.Fatal("co64 not parsed")
	}
	faults, ranges := tk.BuildSampleRanges(res.Mdats, DefaultLimits)
	if len(faults) != 0 || len(ranges) != 12 {
		t.Fatalf("co64 rebuild failed: %v", faults)
	}
}
