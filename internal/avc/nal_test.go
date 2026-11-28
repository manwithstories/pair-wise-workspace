package avc

import (
	"encoding/binary"
	"testing"

	"bcastq/internal/media"
)

// buildSample 用 4 字节长度前缀拼接若干 NAL，nalType 为各 NAL 类型。
func buildSample(prefixSize int, nals []struct {
	typ byte
	len int
}) []byte {
	var out []byte
	for _, n := range nals {
		body := make([]byte, n.len)
		body[0] = (1 << 5) | (n.typ & 0x1f) // nal_ref_idc=1
		switch prefixSize {
		case 1:
			out = append(out, byte(n.len))
		case 2:
			b := make([]byte, 2)
			binary.BigEndian.PutUint16(b, uint16(n.len))
			out = append(out, b...)
		default:
			b := make([]byte, 4)
			binary.BigEndian.PutUint32(b, uint32(n.len))
			out = append(out, b...)
		}
		out = append(out, body...)
	}
	return out
}

func TestInspectCleanIDRSample(t *testing.T) {
	// IDR(5) + SPS(7) 同一样本，常见于关键帧样本。
	data := buildSample(4, []struct {
		typ byte
		len int
	}{{7, 8}, {5, 20}})
	rep := InspectSample(0, data, 4)
	if len(rep.Faults) != 0 {
		t.Fatalf("unexpected faults: %v", rep.Faults)
	}
	if !rep.HasIDR || len(rep.NALs) != 2 {
		t.Fatalf("report wrong: %+v", rep)
	}
	if rep.NALs[1].Type != 5 || !rep.NALs[1].IsIDR {
		t.Fatalf("IDR not recognized: %+v", rep.NALs[1])
	}
	if rep.NALs[1].DataOffset != 4+8+4 {
		t.Fatalf("data offset=%d", rep.NALs[1].DataOffset)
	}
}

func TestInspectNonIDR(t *testing.T) {
	data := buildSample(4, []struct {
		typ byte
		len int
	}{{1, 30}})
	rep := InspectSample(3, data, 4)
	if rep.HasIDR || len(rep.Faults) != 0 {
		t.Fatalf("non-IDR sample wrong: %+v", rep)
	}
}

func TestNALLengthExceedsSample(t *testing.T) {
	// 声明 100 字节但样本只有 4+10。
	data := buildSample(4, []struct {
		typ byte
		len int
	}{{1, 10}})
	binary.BigEndian.PutUint32(data, 100)
	rep := InspectSample(0, data, 4)
	if !rep.Faults.HasCode(media.FaultNALLengthInvalid) {
		t.Fatalf("expected NAL_LENGTH_INVALID, got %v", rep.Faults.Codes())
	}
	if rep.Faults[0].FileOffset != 0 || rep.Faults[0].SampleIdx != 0 {
		t.Fatalf("fault location wrong: %+v", rep.Faults[0])
	}
}

func TestTruncatedPrefix(t *testing.T) {
	data := []byte{0, 0} // 只剩 2 字节，4 字节前缀读不全
	rep := InspectSample(1, data, 4)
	if !rep.Faults.HasCode(media.FaultNALLengthInvalid) {
		t.Fatalf("expected truncation fault, got %v", rep.Faults.Codes())
	}
}

func TestForbiddenBit(t *testing.T) {
	data := buildSample(4, []struct {
		typ byte
		len int
	}{{1, 10}})
	data[4] |= 0x80 // 置 forbidden_zero_bit
	rep := InspectSample(0, data, 4)
	if !rep.Faults.HasCode(media.FaultNALLengthInvalid) || !rep.NALs[0].Forbidden {
		t.Fatalf("forbidden bit not detected: %+v", rep)
	}
}

func TestOneBytePrefix(t *testing.T) {
	data := buildSample(1, []struct {
		typ byte
		len int
	}{{5, 5}})
	rep := InspectSample(0, data, 1)
	if len(rep.Faults) != 0 || !rep.HasIDR {
		t.Fatalf("1-byte prefix parse failed: %+v", rep)
	}
}

func TestVerifySyncFrameConflict(t *testing.T) {
	// 样本 0 实际为非 IDR，但 stss 声明为同步帧。
	nonIDR := buildSample(4, []struct {
		typ byte
		len int
	}{{1, 12}})
	idr := buildSample(4, []struct {
		typ byte
		len int
	}{{5, 12}})
	reports := map[int]*SampleReport{
		0: InspectSample(0, nonIDR, 4),
		1: InspectSample(1, idr, 4),
	}
	expected := []SyncExpectation{
		{SampleIdx: 0, DeclaredIDR: true, FileOffset: 100, StartTicks: 0, EndTicks: 1001},
		{SampleIdx: 1, DeclaredIDR: false, FileOffset: 200, StartTicks: 1001, EndTicks: 2002},
	}
	faults := VerifySyncFrames(reports, expected)
	if len(faults) != 2 {
		t.Fatalf("want 2 conflicts, got %d: %v", len(faults), faults)
	}
	for _, f := range faults {
		if f.Code != media.FaultIDRConflict || f.Interval == nil || f.FileOffset < 0 {
			t.Fatalf("conflict missing location: %+v", f)
		}
	}
}

func TestVerifySyncFramesClean(t *testing.T) {
	idr := buildSample(4, []struct {
		typ byte
		len int
	}{{5, 12}})
	nonIDR := buildSample(4, []struct {
		typ byte
		len int
	}{{1, 12}})
	reports := map[int]*SampleReport{
		0: InspectSample(0, idr, 4),
		1: InspectSample(1, nonIDR, 4),
	}
	expected := []SyncExpectation{
		{SampleIdx: 0, DeclaredIDR: true, FileOffset: 100, StartTicks: 0, EndTicks: 1001},
		{SampleIdx: 1, DeclaredIDR: false, FileOffset: 200, StartTicks: 1001, EndTicks: 2002},
	}
	if faults := VerifySyncFrames(reports, expected); len(faults) != 0 {
		t.Fatalf("clean sync verification should pass, got %v", faults)
	}
}
