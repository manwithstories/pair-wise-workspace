package isobmff

import (
	"testing"

	"bcastq/internal/media"
)

func TestTimelineDTSAndSignedCTTS(t *testing.T) {
	res := walkBytes(t, buildFixture(cleanSpec()))
	tk := res.VideoTrack()
	if f, _ := tk.BuildSampleRanges(res.Mdats, DefaultLimits); len(f) != 0 {
		t.Fatalf("range faults: %v", f)
	}
	tl, faults := tk.BuildTimeline()
	if len(faults) != 0 {
		t.Fatalf("timeline faults: %v", faults)
	}
	if tl.Samples[0].DTS != 0 || tl.Samples[1].DTS != 1001 {
		t.Fatalf("dts wrong: %+v", tl.Samples[:2])
	}
	// ctts v1 有符号偏移：样本 0 cto=-100 => PTS = DTS-100；样本 1 cto=0。
	if tl.Samples[0].PTS != -100 {
		t.Fatalf("sample0 pts=%d want -100", tl.Samples[0].PTS)
	}
	if tl.Samples[1].PTS != 1001 {
		t.Fatalf("sample1 pts=%d want 1001", tl.Samples[1].PTS)
	}
}

func TestTimelineToCommonTimebase(t *testing.T) {
	res := walkBytes(t, buildFixture(cleanSpec()))
	tk := res.VideoTrack()
	if f, _ := tk.BuildSampleRanges(res.Mdats, DefaultLimits); len(f) != 0 {
		t.Fatalf("range faults: %v", f)
	}
	tl, faults := tk.BuildTimeline()
	if len(faults) != 0 {
		t.Fatalf("timeline faults: %v", faults)
	}
	// 24000 时基下 1001 刻度 -> 90000 公共时基。
	got, err := tl.ToCommon(1001, media.Rat{Num: 90000, Den: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got != 3754 { // 1001*90000/24000 = 3753.75 -> 3754
		t.Fatalf("common ticks=%d want 3754", got)
	}
}
