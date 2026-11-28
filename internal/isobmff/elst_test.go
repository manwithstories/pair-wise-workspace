package isobmff

import (
	"testing"

	"github.com/abema/go-mp4"
)

// buildTimelineTrack 构造一条带 12 样本、单 stts 条目的最小可重建轨道。
func buildTimelineTrack() *Track {
	n := 12
	t := &Track{Timescale: 24000, SampleCount: n}
	t.Stts = &mp4.Stts{EntryCount: 1, Entries: []mp4.SttsEntry{{SampleCount: uint32(n), SampleDelta: 1001}}}
	t.SampleRanges = make([]ByteRange, n)
	return t
}

func TestTimelineWithoutEditList(t *testing.T) {
	tk := buildTimelineTrack()
	tl, faults := tk.BuildTimeline()
	if len(faults) != 0 {
		t.Fatalf("faults: %v", faults)
	}
	if tl.HasEdit || tl.EditShift != 0 {
		t.Fatalf("no elst expected: %+v", tl)
	}
	if tl.Samples[0].PTS != 0 {
		t.Fatalf("first PTS=%d want 0", tl.Samples[0].PTS)
	}
}

func TestTimelineEditListShiftsPTS(t *testing.T) {
	tk := buildTimelineTrack()
	// v0 编辑列表，media_time=2002（2 帧）整体前移呈现时间。
	tk.Elst = &mp4.Elst{
		FullBox: mp4.FullBox{},
		Entries: []mp4.ElstEntry{{
			SegmentDurationV0: 12000, MediaTimeV0: 2002, MediaRateInteger: 1,
		}},
	}
	tl, faults := tk.BuildTimeline()
	if len(faults) != 0 || !tl.HasEdit || tl.EditShift != 2002 {
		t.Fatalf("edit not applied: %+v faults=%v", tl, faults)
	}
	// 样本 0 的 DTS=0，应用 media_time 平移后 PTS = 0 - 2002 = -2002。
	if tl.Samples[0].PTS != -2002 {
		t.Fatalf("edited sample0 PTS=%d want -2002", tl.Samples[0].PTS)
	}
	if tl.Samples[1].PTS != 1001-2002 {
		t.Fatalf("edited sample1 PTS=%d want -1001", tl.Samples[1].PTS)
	}
}

func TestTimelineEmptyEditSkipped(t *testing.T) {
	tk := buildTimelineTrack()
	// 首条空编辑 media_time=-1 应被跳过，不产生平移。
	tk.Elst = &mp4.Elst{
		FullBox: mp4.FullBox{},
		Entries: []mp4.ElstEntry{
			{SegmentDurationV0: 100, MediaTimeV0: -1, MediaRateInteger: 1},
			{SegmentDurationV0: 12000, MediaTimeV0: 500, MediaRateInteger: 1},
		},
	}
	tl, faults := tk.BuildTimeline()
	if len(faults) != 0 || !tl.HasEdit || tl.EditShift != 500 {
		t.Fatalf("empty edit handling wrong: %+v faults=%v", tl, faults)
	}
	if tl.Samples[0].PTS != -500 {
		t.Fatalf("PTS after second edit=%d want -500", tl.Samples[0].PTS)
	}
}

func TestUnknownBoxSafelySkipped(t *testing.T) {
	// 构造尺寸自洽文件：ftyp + 多个 free 填充盒（ISO BMFF 定义的可忽略盒）。
	// 走查器对不处理的盒类型走默认 Expand/跳过路径，必须无故障、不 panic。
	ftyp := box("ftyp", append([]byte("isom"), u32(0x200, 0x69736F6D)...))
	data := append([]byte{}, ftyp...)
	for i := 0; i < 3; i++ {
		data = append(data, box("free", []byte{0xDE, 0xAD, byte(i), 0xEF})...)
	}
	res := walkBytes(t, data)
	if len(res.Faults) != 0 {
		t.Fatalf("well-formed skippable boxes must not fault: %v", res.Faults)
	}
}
