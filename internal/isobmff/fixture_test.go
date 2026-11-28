package isobmff

import (
	"encoding/binary"
	"math/rand/v2"
)

// 本文件只为测试构造最小可解析的 AVC MP4 字节流，不依赖外部素材。
// 盒层级：ftyp, moov(trak(mdia(mdhd,hdlr,minf(stbl(stsd(avc1(avcC)),
// stts,ctts,stss,stsc,stsz,stco)))), mdat。

type fixSample struct {
	isIDR  bool
	size   int
	cto    int32 // 有符号合成偏移（v1 ctts）
	nalLen int   // 样本内首个 NAL 长度前缀声明值，0 表示与实际一致
}

// fixtureSpec 描述一个合成素材。
type fixtureSpec struct {
	timescale uint32
	delta     uint32 // 每样本 stts delta
	samples   []fixSample
	// 损坏注入开关。
	truncateMdat int  // >0 时文件截断为 mdat 起点+该字节数
	badSttsCount bool // stts 条目数与样本数不符
	badNALLength bool // 首个样本 NAL 长度前缀越界
	useCo64      bool
}

func box(type4 string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out, uint32(8+len(payload)))
	copy(out[4:8], type4)
	copy(out[8:], payload)
	return out
}

func fullBox(type4 string, version byte, payload []byte) []byte {
	hdr := []byte{version, 0, 0, 0}
	return box(type4, append(hdr, payload...))
}

func u32(v ...uint32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.BigEndian.PutUint32(b[4*i:], x)
	}
	return b
}

func i32(v ...int32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.BigEndian.PutUint32(b[4*i:], uint32(x))
	}
	return b
}

// buildFixture 构造完整素材字节，返回字节流与每个样本的真实字节范围（基于 1 chunk）。
func buildFixture(spec fixtureSpec) []byte {
	if spec.timescale == 0 {
		spec.timescale = 24000
	}
	if spec.delta == 0 {
		spec.delta = 1001
	}
	// 构造样本载荷：每样本 = 4 字节 NAL 长度 + NAL 头（含 nal_ref_idc/type）+ 填充。
	mdatPayload := make([]byte, 0)
	for i, s := range spec.samples {
		nalType := byte(1) // 非 IDR 切片
		if s.isIDR {
			nalType = 5
		}
		body := make([]byte, s.size-4)
		body[0] = (1 << 5) | (nalType & 0x1f) // nal_ref_idc=1
		rng := rand.NewChaCha8([32]byte{uint8(i), uint8(s.size)})
		rng.Read(body[1:])
		nalLen := s.size - 4
		if spec.badNALLength && i == 0 {
			nalLen += 50 // 声明超出样本边界
		}
		if s.nalLen > 0 {
			nalLen = s.nalLen
		}
		mdatPayload = append(mdatPayload, u32(uint32(nalLen))...)
		mdatPayload = append(mdatPayload, body...)
	}

	stbl := buildStbl(spec, len(mdatPayload), 0)
	mdhd := fullBox("mdhd", 0, append(u32(0, 0, spec.timescale, uint32(spec.delta)*uint32(len(spec.samples))),
		0x55, 0xC4, 0, 0, 0, 0)) // language=und, pre_defined=0
	hdlr := box("hdlr", append([]byte{0, 0, 0, 0}, append([]byte("mhlrvide"), append([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, []byte("v")...)...)...))
	// 第一遍量出 moov 尺寸（占位 offset 与真实值等宽，盒大小不变）。
	moovSize := len(box("moov", box("trak", box("mdia", append(append(mdhd, hdlr...), box("minf", stbl)...)))))
	ftyp := box("ftyp", append([]byte("isom"), u32(0x200, 0x69736F6D)...))
	// chunk offset = ftyp 尺寸 + moov 尺寸 + mdat 头（8）。
	chunkOff := uint32(len(ftyp) + moovSize + 8)
	stbl = buildStbl(spec, len(mdatPayload), chunkOff)
	minf := box("minf", stbl)
	mdia := box("mdia", append(append(mdhd, hdlr...), minf...))
	moov := box("moov", box("trak", mdia))
	mdat := box("mdat", mdatPayload)
	out := append(append(ftyp, moov...), mdat...)
	if spec.truncateMdat > 0 {
		mdatOff := len(ftyp) + len(moov)
		cut := mdatOff + spec.truncateMdat
		if cut < len(out) {
			out = out[:cut]
		}
	}
	return out
}
