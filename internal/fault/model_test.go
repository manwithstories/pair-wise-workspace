package fault

import (
	"errors"
	"fmt"
	"testing"
)

func TestFaultFormatIncludesCoordinates(t *testing.T) {
	f := New(KindTruncated, "mdat ends early").
		At(2, "vide", ByteRange{Start: 4096, End: 4200}).
		AtTime(TimePosAt(90000, 90000)).
		AsError()
	got := f.Error()
	for _, want := range []string{"truncated", "track=2", "handler=vide", "[4096,4200)", "t=1000000us"} {
		if !contains(got, want) {
			t.Fatalf("fault %q missing %q", got, want)
		}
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

func TestFaultUnwrap(t *testing.T) {
	cause := errors.New("boom")
	f := Wrap(KindStructure, cause, "bad box")
	if !errors.Is(f, cause) {
		t.Fatal("fault should unwrap to cause")
	}
}

func TestCorruptRangesMerges(t *testing.T) {
	var l List
	l.Add(New(KindGap, "a").At(1, "", ByteRange{10, 20}).AsError())
	l.Add(New(KindGap, "b").At(1, "", ByteRange{20, 30}).AsError())
	l.Add(New(KindGap, "c").At(1, "", ByteRange{40, 50}).AsError())
	l.Add(New(KindTruncated, "warn only").At(1, "", ByteRange{60, 70})) // warning, excluded
	got := l.CorruptRanges()
	if len(got) != 2 {
		t.Fatalf("want 2 ranges, got %v", got)
	}
	if got[0] != (ByteRange{10, 30}) {
		t.Fatalf("first range = %v", got[0])
	}
	if got[1] != (ByteRange{40, 50}) {
		t.Fatalf("second range = %v", got[1])
	}
}

func TestCorruptRangesAbsorbsOverlap(t *testing.T) {
	var l List
	l.Add(New(KindGap, "a").At(1, "", ByteRange{10, 50}).AsError())
	l.Add(New(KindGap, "b").At(1, "", ByteRange{20, 30}).AsError())
	got := l.CorruptRanges()
	if len(got) != 1 || got[0] != (ByteRange{10, 50}) {
		t.Fatalf("got %v", got)
	}
}

func TestSortIsDeterministic(t *testing.T) {
	var l List
	l.Add(New(KindMetadata, "late").At(3, "", ByteRange{100, 110}))
	l.Add(New(KindTrack, "early").At(1, "", ByteRange{10, 20}))
	l.Add(New(KindKeyframe, "same offsets").At(2, "", ByteRange{10, 20}))
	l.Sort()
	items := l.Items()
	if items[0].TrackID != 1 {
		t.Fatalf("first should be track 1, got %+v", items[0])
	}
	if items[1].TrackID != 2 {
		t.Fatalf("second should be track 2, got %+v", items[1])
	}
	if items[2].Bytes.Start != 100 {
		t.Fatalf("third should be offset 100, got %+v", items[2])
	}
}

func TestCountAndHasErrors(t *testing.T) {
	var l List
	l.Add(New(KindKeyframe, "x"))
	l.Add(New(KindGap, "y").AsError())
	if !l.HasErrors() {
		t.Fatal("should report errors")
	}
	c := l.CountByKind()
	if c[KindKeyframe] != 1 || c[KindGap] != 1 {
		t.Fatalf("counts = %v", c)
	}
}

func TestFirst(t *testing.T) {
	var l List
	l.Add(New(KindKeyframe, "k"))
	f, ok := l.First(KindKeyframe)
	if !ok || f.Message != "k" {
		t.Fatalf("got %+v ok=%v", f, ok)
	}
	if _, ok := l.First(KindDigest); ok {
		t.Fatal("no digest fault expected")
	}
}

func TestByteRangeHelpers(t *testing.T) {
	r := ByteRange{10, 20}
	if r.Len() != 10 || r.IsEmpty() {
		t.Fatal("len")
	}
	if !r.Overlaps(ByteRange{15, 25}) || r.Overlaps(ByteRange{20, 25}) {
		t.Fatal("overlap")
	}
	if !r.Contains(10) || r.Contains(20) {
		t.Fatal("contains")
	}
	if !(ByteRange{5, 5}).IsEmpty() {
		t.Fatal("inverted/empty range")
	}
	if s := fmt.Sprint(r); s != "[10,20)" {
		t.Fatalf("string = %s", s)
	}
}

func TestTimePosInvalid(t *testing.T) {
	p := TimePosAt(10, 0)
	if p.Valid {
		t.Fatal("zero rate must be invalid")
	}
	if p.String() != "t=?" {
		t.Fatalf("got %s", p.String())
	}
}
