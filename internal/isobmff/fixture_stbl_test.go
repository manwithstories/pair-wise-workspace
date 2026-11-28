package isobmff

import "encoding/binary"

// buildStbl 构造 stbl 盒（stsd/avc1/avcC + 各样本表）。
// chunkOff 由调用方两遍计算给出；占位与真实条目等宽，盒大小不变。
func buildStbl(spec fixtureSpec, mdatPayloadLen int, chunkOff uint32) []byte {
	n := uint32(len(spec.samples))
	// stsd -> avc1 -> avcC（lengthSizeMinusOne=3 => 4 字节长度前缀）。
	avcC := []byte{1, 66, 0, 31, 0xFF, 0xE1, 0, 3, 0x67, 0x42, 0, 0, 1, 0, 4, 0x68, 0xCE, 0x38, 0x80}
	avc1 := make([]byte, 78)
	copy(avc1[4:8], "avc1")
	copy(avc1, []byte{0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 240, 0, 160, 0, 0, 0, 0, 1, 0x18, 0, 0, 0})
	copy(avc1[36:42], []byte{0, 1, 0, 0, 0, 0})
	avc1Box := box("avc1", append(avc1, box("avcC", avcC)...))
	stsd := fullBox("stsd", 0, append(u32(1), avc1Box...))

	sttsCount := n
	if spec.badSttsCount {
		sttsCount = n + 3
	}
	stts := fullBox("stts", 0, u32(1, sttsCount, spec.delta))

	// ctts v1（有符号）。
	hasCtts := false
	for _, s := range spec.samples {
		if s.cto != 0 {
			hasCtts = true
		}
	}
	var ctts []byte
	if hasCtts {
		p := u32(n)
		for _, s := range spec.samples {
			p = append(p, u32(1)...)
			p = append(p, i32(s.cto)...)
		}
		ctts = fullBox("ctts", 1, p)
	}

	// stss：IDR 样本（1 基序号）。
	var idr []uint32
	for i, s := range spec.samples {
		if s.isIDR {
			idr = append(idr, uint32(i+1))
		}
	}
	stss := fullBox("stss", 0, u32(append([]uint32{uint32(len(idr))}, idr...)...))

	stsc := fullBox("stsc", 0, u32(1, 1, n, 1))
	// stsz：sample_size=0（逐样本尺寸）+ sample_count=n + 每样本尺寸。
	sizes := []uint32{0, n}
	for _, s := range spec.samples {
		sizes = append(sizes, uint32(s.size))
	}
	stsz := fullBox("stsz", 0, u32(sizes...))

	var stco []byte
	if spec.useCo64 {
		p := append(u32(1), u64b(chunkOff)...)
		stco = fullBox("co64", 0, p)
	} else {
		stco = fullBox("stco", 0, u32(1, chunkOff))
	}
	return box("stbl", append(append(append(append(append(append(stsd, stts...), ctts...), stss...), stsc...), stsz...), stco...))
}

func u64b(v uint32) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, uint64(v))
	return b
}
