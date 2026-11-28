package isobmff

import (
	"bytes"
	"testing"

	"bcastq/internal/media"
)

func cleanSpec() fixtureSpec {
	spec := fixtureSpec{timescale: 24000, delta: 1001}
	for i := 0; i < 12; i++ {
		spec.samples = append(spec.samples, fixSample{
			isIDR: i%6 == 0, size: 100 + i, cto: int32((i%3)*100 - 100),
		})
	}
	return spec
}

func walkBytes(t *testing.T, b []byte) *Result {
	t.Helper()
	res, err := Walk(bytes.NewReader(b), DefaultLimits)
	if err != nil {
		t.Fatalf("Walk returned hard error: %v", err)
	}
	return res
}

func TestWalkCleanFixture(t *testing.T) {
	res := walkBytes(t, buildFixture(cleanSpec()))
	if len(res.Faults) != 0 {
		t.Fatalf("unexpected faults: %v", res.Faults)
	}
	if len(res.Mdats) != 1 {
		t.Fatalf("mdat count=%d", len(res.Mdats))
	}
	tk := res.VideoTrack()
	if tk == nil || tk.Handler != "vide" || tk.Timescale != 24000 {
		t.Fatalf("video track not found: %+v", tk)
	}
	if len(tk.AvcC) == 0 || tk.AvcC[4]&0x03 != 3 {
		t.Fatalf("avcC lengthSizeMinusOne not parsed: %x", tk.AvcC)
	}
}

func TestTruncatedMdat(t *testing.T) {
	spec := cleanSpec()
	spec.truncateMdat = 40 // 只保留 mdat 头后少量字节
	res := walkBytes(t, buildFixture(spec))
	if !res.Faults.HasCode(media.FaultBoxTruncated) {
		t.Fatalf("expected BOX_TRUNCATED, got %v", res.Faults.Codes())
	}
	if res.Faults[0].FileOffset < 0 {
		t.Fatalf("truncation must carry first offset: %+v", res.Faults[0])
	}
}

func TestDepthLimit(t *testing.T) {
	lim := DefaultLimits
	lim.MaxDepth = 3 // trak(mdia...) 必然超深
	res, err := Walk(bytes.NewReader(buildFixture(cleanSpec())), lim)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Faults.HasCode(media.FaultBoxDepthExceeded) {
		t.Fatalf("expected depth fault, got %v", res.Faults.Codes())
	}
}

func TestLargeSizeBoxHeader(t *testing.T) {
	// 使用 64 位 largesize 的 mdat（size=1 + 扩展尺寸）。
	payload := []byte{1, 2, 3, 4}
	hdr := make([]byte, 16)
	hdr[3] = 1
	copy(hdr[4:8], "mdat")
	for i, v := range []byte{0, 0, 0, 0, 0, 0, 0, 20} {
		hdr[8+i] = v
	}
	ftyp := box("ftyp", append([]byte("isom"), u32(0x200, 0x69736F6D)...))
	data := append(append(ftyp, hdr...), payload...)
	res := walkBytes(t, data)
	if len(res.Faults) != 0 {
		t.Fatalf("largesize parse faults: %v", res.Faults)
	}
	if len(res.Mdats) != 1 || res.Mdats[0].HeaderSize != 16 {
		t.Fatalf("largesize mdat not recognized: %+v", res.Mdats)
	}
}
