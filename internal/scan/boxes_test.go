package scan

import (
	"bytes"
	"encoding/binary"
	"testing"

	"mediarc/internal/media"
)

// boxBytes builds a small-header box.
func boxBytes(typ string, payload []byte) []byte {
	b := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(b, uint32(8+len(payload)))
	copy(b[4:], typ)
	copy(b[8:], payload)
	return b
}

// largeBoxBytes builds an extended-length (64-bit size) box.
func largeBoxBytes(typ string, payload []byte) []byte {
	b := make([]byte, 16+len(payload))
	binary.BigEndian.PutUint32(b, 1)
	copy(b[4:], typ)
	binary.BigEndian.PutUint64(b[8:], uint64(16+len(payload)))
	copy(b[16:], payload)
	return b
}

func ftypBytes() []byte {
	return boxBytes("ftyp", []byte("isom\x00\x00\x00\x01isom"))
}

func scanBytes(t *testing.T, data []byte) (*Boxes, *media.FaultList) {
	t.Helper()
	fl := media.NewFaultList()
	bx, err := ScanBoxes(bytes.NewReader(data), int64(len(data)), fl)
	if err != nil {
		t.Fatalf("ScanBoxes: %v", err)
	}
	return bx, fl
}

func faultCodes(fl *media.FaultList) []media.FaultCode {
	var out []media.FaultCode
	for _, g := range fl.All() {
		out = append(out, g.Code)
	}
	return out
}

func TestExtendedLengthBox(t *testing.T) {
	payload := bytes.Repeat([]byte{0xab}, 32)
	data := append(ftypBytes(), largeBoxBytes("free", payload)...)
	data = append(data, boxBytes("mdat", []byte{1, 2, 3})...)
	bx, fl := scanBytes(t, data)
	if fl.Total() != 0 {
		t.Fatalf("unexpected faults: %v", faultCodes(fl))
	}
	if len(bx.All) != 3 {
		t.Fatalf("want 3 boxes, got %d", len(bx.All))
	}
	free := bx.All[1]
	if free.Type != "free" || free.HeaderSize != 16 {
		t.Fatalf("bad extended box: %+v", free)
	}
	if free.DataSize() != int64(len(payload)) {
		t.Fatalf("bad payload size: %d", free.DataSize())
	}
}

func TestBoxSizeOverflowRejected(t *testing.T) {
	var hdr [16]byte
	binary.BigEndian.PutUint32(hdr[0:], 1)
	copy(hdr[4:], "free")
	binary.BigEndian.PutUint64(hdr[8:], 0xFFFFFFFFFFFFFFFF)
	data := append(ftypBytes(), hdr[:]...)
	_, fl := scanBytes(t, data)
	codes := faultCodes(fl)
	if len(codes) != 1 || codes[0] != media.FaultBoxSizeOverflow {
		t.Fatalf("want F1002, got %v", codes)
	}
}

func TestBoxHeaderTruncated(t *testing.T) {
	data := append(ftypBytes(), 0x00, 0x00, 0x00, 0x14, 'm', 'd')
	bx, fl := scanBytes(t, data)
	codes := faultCodes(fl)
	if len(codes) != 1 || codes[0] != media.FaultBoxHeaderTruncated {
		t.Fatalf("want F1001, got %v", codes)
	}
	gap := fl.All()[0]
	if gap.Offset != int64(len(ftypBytes())) {
		t.Fatalf("gap offset=%d, want %d", gap.Offset, len(ftypBytes()))
	}
	if gap.Length != 6 {
		t.Fatalf("gap length=%d, want 6", gap.Length)
	}
	if len(bx.All) != 1 {
		t.Fatalf("complete boxes must be preserved, got %d", len(bx.All))
	}
}

func TestBoxOutOfRange(t *testing.T) {
	bad := boxBytes("free", []byte{1, 2})
	binary.BigEndian.PutUint32(bad, 1000) // declared size beyond EOF
	data := append(ftypBytes(), bad...)
	_, fl := scanBytes(t, data)
	codes := faultCodes(fl)
	if len(codes) != 1 || codes[0] != media.FaultBoxOutOfRange {
		t.Fatalf("want F1003, got %v", codes)
	}
}

func TestMdatTailTruncationIsNotABoxFault(t *testing.T) {
	mdat := boxBytes("mdat", []byte{1, 2, 3, 4})
	binary.BigEndian.PutUint32(mdat, 8+100) // declares 100 payload bytes
	data := append(ftypBytes(), mdat...)
	bx, fl := scanBytes(t, data)
	for _, c := range faultCodes(fl) {
		if c == media.FaultBoxOutOfRange {
			t.Fatalf("truncated mdat must not be a box-level fault")
		}
	}
	var m *Box
	for i := range bx.All {
		if bx.All[i].Type == "mdat" {
			m = &bx.All[i]
		}
	}
	if m == nil {
		t.Fatal("mdat box not recorded")
	}
	if m.End() <= int64(len(data)) {
		t.Fatalf("declared mdat end should exceed file size")
	}
}

func TestContainerExpansion(t *testing.T) {
	moov := boxBytes("moov", boxBytes("free", []byte{9}))
	data := append(ftypBytes(), moov...)
	bx, fl := scanBytes(t, data)
	if fl.Total() != 0 {
		t.Fatalf("unexpected faults: %v", faultCodes(fl))
	}
	if len(bx.All) != 3 || bx.All[2].Path != "moov/free" {
		t.Fatalf("bad expansion: %+v", bx.All)
	}
}
