package remux

import (
	"os"
	"path/filepath"
	"testing"

	"bcastq/internal/isobmff"
)

// buildSource 用 isobmff 测试夹具生成一个真实源文件并完成解析。
func buildSource(t *testing.T) (string, *isobmff.Result) {
	t.Helper()
	dir := t.TempDir()
	// 复用与 isobmff 包相同的夹具布局：通过本包内的等价最小构造器。
	data := cleanMP4(t)
	srcPath := filepath.Join(dir, "src.mp4")
	if err := os.WriteFile(srcPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	res, err := isobmff.Walk(f, isobmff.DefaultLimits)
	if err != nil || len(res.Faults) != 0 {
		t.Fatalf("source parse: %v faults=%v", err, res.Faults)
	}
	return srcPath, res
}

func TestRemuxRoundTrip(t *testing.T) {
	srcPath, res := buildSource(t)
	src, err := os.Open(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dstPath := filepath.Join(t.TempDir(), "out.mp4")
	dst, err := os.OpenFile(dstPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if faults := Remux(src, dst, res); len(faults) != 0 {
		dst.Close()
		t.Fatalf("remux faults: %v", faults)
	}
	dst.Close()

	// 输出必须可重新解析，且无故障。
	out, err := os.Open(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	res2, err := isobmff.Walk(out, isobmff.DefaultLimits)
	if err != nil || len(res2.Faults) != 0 {
		t.Fatalf("output parse: %v faults=%v", err, res2.Faults)
	}
	tk2 := res2.VideoTrack()
	faults, ranges := tk2.BuildSampleRanges(res2.Mdats, isobmff.DefaultLimits)
	if len(faults) != 0 {
		t.Fatalf("rebuilt ranges invalid: %v", faults)
	}
	// 样本数量与时间戳保留。
	tl, tf := tk2.BuildTimeline()
	if len(tf) != 0 || len(ranges) != 12 {
		t.Fatalf("timeline/sample count mismatch: %v %d", tf, len(ranges))
	}
	if tl.Samples[1].DTS != 1001 || tl.Samples[0].PTS != -100 {
		t.Fatalf("timestamps not preserved: %+v", tl.Samples[:2])
	}
	// 新偏移必须全部落在新 mdat 载荷内。
	m := res2.Mdats[0]
	for i, r := range ranges {
		if r.Start < m.PayloadStart || r.End > m.PayloadEnd {
			t.Fatalf("rebuilt sample %d outside mdat: %+v mdat=%+v", i, r, m)
		}
	}
}

func TestRemuxRejectsNoVideo(t *testing.T) {
	srcPath, _ := buildSource(t)
	src, _ := os.Open(srcPath)
	defer src.Close()
	dst, _ := os.OpenFile(filepath.Join(t.TempDir(), "x.mp4"),
		os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	defer dst.Close()
	empty := &isobmff.Result{}
	if faults := Remux(src, dst, empty); len(faults) == 0 {
		t.Fatal("missing video track must fault")
	}
}
