package remux

import (
	"encoding/binary"
	"testing"
)

// cleanMP4 在 remux 测试包内构造一个最小可解析 AVC MP4（12 样本、单 chunk）。
// 与 isobmff 夹具同构，但独立维护，避免测试代码进入生产包。
func cleanMP4(t *testing.T) []byte {
	t.Helper()
	const n = 12
	var mdat []byte
	sizes := make([]uint32, n)
	var idr []uint32
	for i := 0; i < n; i++ {
		size := 100 + i
		sizes[i] = uint32(size)
		nalType := byte(1)
		if i%6 == 0 {
			nalType = 5
			idr = append(idr, uint32(i+1))
		}
		body := make([]byte, size-4)
		body[0] = (1 << 5) | (nalType & 0x1f)
		prefix := make([]byte, 4)
		binary.BigEndian.PutUint32(prefix, uint32(size-4))
		mdat = append(mdat, prefix...)
		mdat = append(mdat, body...)
	}
	u32 := func(v ...uint32) []byte {
		b := make([]byte, 4*len(v))
		for i, x := range v {
			binary.BigEndian.PutUint32(b[4*i:], x)
		}
		return b
	}
	box := func(typ string, p []byte) []byte {
		out := make([]byte, 8+len(p))
		binary.BigEndian.PutUint32(out, uint32(8+len(p)))
		copy(out[4:], typ)
		copy(out[8:], p)
		return out
	}
	full := func(typ string, ver byte, p []byte) []byte {
		return box(typ, append([]byte{ver, 0, 0, 0}, p...))
	}
	avcC := []byte{1, 66, 0, 31, 0xFF, 0xE1, 0, 3, 0x67, 0x42, 0, 0, 1, 0, 4, 0x68, 0xCE, 0x38, 0x80}
	avc1 := make([]byte, 78)
	copy(avc1[4:8], "avc1")
	stsd := full("stsd", 0, append(u32(1), box("avc1", append(avc1, box("avcC", avcC)...))...))
	stts := full("stts", 0, u32(1, n, 1001))
	// 有符号 ctts v1。
	cttsPayload := u32(n)
	for i := 0; i < n; i++ {
		cttsPayload = append(cttsPayload, u32(1)...)
		cttsPayload = append(cttsPayload, u32(uint32(int32((i%3)*100-100)))...)
	}
	ctts := full("ctts", 1, cttsPayload)
	stss := full("stss", 0, u32(append([]uint32{uint32(len(idr))}, idr...)...))
	stsc := full("stsc", 0, u32(1, 1, n, 1))
	stszVals := append([]uint32{0, n}, sizes...)
	stsz := full("stsz", 0, u32(stszVals...))
	// 两遍计算 chunk offset：先用占位，量出 moov 尺寸再回填。
	buildStbl := func(off uint32) []byte {
		stco := full("stco", 0, u32(1, off))
		return box("stbl", append(append(append(append(append(stsd, stts...), ctts...), stss...), append(stsc, stsz...)...), stco...))
	}
	mdhd := full("mdhd", 0, append(u32(0, 0, 24000, 1001*n), 0x55, 0xC4, 0, 0, 0, 0))
	hdlrPayload := append([]byte{0, 0, 0, 0}, []byte("mhlrvide")...)
	hdlrPayload = append(hdlrPayload, make([]byte, 12)...)
	hdlrPayload = append(hdlrPayload, 'v')
	hdlr := box("hdlr", hdlrPayload)
	probeMoov := box("moov", box("trak", box("mdia", append(append(mdhd, hdlr...), box("minf", buildStbl(0))...))))
	ftyp := box("ftyp", append([]byte("isom"), u32(0x200, 0x69736F6D)...))
	chunkOff := uint32(len(ftyp) + len(probeMoov) + 8)
	moov := box("moov", box("trak", box("mdia", append(append(mdhd, hdlr...), box("minf", buildStbl(chunkOff))...))))
	mdatBox := box("mdat", mdat)
	out := append(append(ftyp, moov...), mdatBox...)
	return out
}
