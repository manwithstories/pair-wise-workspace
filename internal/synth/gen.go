// Package synth 用纯 Go 字节拼装生成带时间戳的 AVC MP4 节目素材，
// 不引用任何外部文件或真实供应商素材，供 demo 与集成测试使用。
package synth

import (
	"encoding/binary"
	"math/rand/v2"
)

// Kind 标识生成素材的损坏注入类型。
type Kind string

const (
	KindClean     Kind = "clean"
	KindTruncated Kind = "truncated"
	KindNAL       Kind = "nal"
	KindDrift     Kind = "drift"
)

// Spec 描述一档合成素材。
type Spec struct {
	Kind       Kind
	Timescale  uint32
	Delta      uint32 // 每样本 stts delta
	SampleN    int
	TargetBPS  int64
	// DriftTick 仅 KindDrift 使用：首帧 PTS 在公共时基上的额外平移。
	DriftTick int64
	// MisalignEnabled + IDRMisalignAt：把指定样本的 stss 标记与实际 IDR
	// 反转（清单传播用例）。用显式布尔区分“不注入”与“索引 0”。
	MisalignEnabled bool
	IDRMisalignAt   int
}

type sample struct {
	isIDR bool
	size  int
}

// MP4 生成一个完整素材字节。返回字节与样本载荷总字节（码率统计用）。
func MP4(s Spec) ([]byte, int64) {
	if s.Timescale == 0 {
		s.Timescale = 24000
	}
	if s.Delta == 0 {
		s.Delta = 1001
	}
	if s.SampleN == 0 {
		s.SampleN = 24
	}
	samples := make([]sample, s.SampleN)
	// 每 6 帧一个 IDR；样本尺寸围绕目标码率给出确定性波动。
	for i := range samples {
		samples[i] = sample{isIDR: i%6 == 0, size: 900 + (i%6)*40}
	}
	mdat, payloadLen := buildMdat(s, samples)
	stbl := buildStbl(s, samples, 0)
	mdhd := fullBox("mdhd", 0,
		append(u32(0, 0, s.Timescale, s.Delta*uint32(s.SampleN)), 0x55, 0xC4, 0, 0, 0, 0))
	hdlr := hdlrBox()
	probeMoov := box("moov", box("trak", box("mdia", append(append(mdhd, hdlr...), box("minf", stbl)...))))
	ftyp := box("ftyp", append([]byte("isom"), u32(0x200, 0x69736F6D)...))
	chunkOff := uint32(len(ftyp) + len(probeMoov) + 8)
	stbl = buildStbl(s, samples, chunkOff)
	moov := box("moov", box("trak", box("mdia", append(append(mdhd, hdlr...), box("minf", stbl)...))))
	out := append(append(ftyp, moov...), box("mdat", mdat)...)
	if s.Kind == KindTruncated {
		mdatOff := len(ftyp) + len(moov)
		cut := mdatOff + 8 + payloadLen/2 // 截断一半样本载荷
		if cut < len(out) {
			out = out[:cut]
		}
	}
	return out, int64(payloadLen)
}

// buildMdat 构造样本载荷；KindNAL 在首样本注入越界 NAL 长度前缀。
func buildMdat(s Spec, samples []sample) ([]byte, int) {
	var mdat []byte
	rng := rand.NewChaCha8([32]byte{7})
	for i, sm := range samples {
		nalType := byte(1)
		if sm.isIDR {
			nalType = 5
		}
		body := make([]byte, sm.size-4)
		body[0] = (1 << 5) | (nalType & 0x1f)
		rng.Read(body[1:])
		nalLen := sm.size - 4
		if s.Kind == KindNAL && i == 0 {
			nalLen += 64 // 声明超出样本边界
		}
		mdat = append(mdat, u32(uint32(nalLen))...)
		mdat = append(mdat, body...)
	}
	return mdat, len(mdat)
}

// buildStbl 构造 stbl；chunkOff 为占位（0）或真实偏移，两遍盒大小一致。
func buildStbl(s Spec, samples []sample, chunkOff uint32) []byte {
	n := uint32(len(samples))
	avcC := []byte{1, 66, 0, 31, 0xFF, 0xE1, 0, 3, 0x67, 0x42, 0, 0, 1, 0, 4, 0x68, 0xCE, 0x38, 0x80}
	avc1 := make([]byte, 78)
	copy(avc1[4:8], "avc1")
	stsd := fullBox("stsd", 0, append(u32(1), box("avc1", append(avc1, box("avcC", avcC)...))...))
	stts := fullBox("stts", 0, u32(1, n, s.Delta))
	// stss：默认 IDR 样本入表；IDRMisalignAt 反转该样本的同步标记，
	// 但样本实际 NAL 不变，从而制造 stss 与 IDR 的声明冲突。
	var idr []uint32
	for i, sm := range samples {
		sync := sm.isIDR
		if s.MisalignEnabled && s.IDRMisalignAt == i {
			sync = !sync
		}
		if sync {
			idr = append(idr, uint32(i+1))
		}
	}
	// 显式分配 entry_count + idr，避免 append 复用 idr 底层数组造成别名覆写。
	stssPayload := make([]uint32, 1+len(idr))
	stssPayload[0] = uint32(len(idr))
	copy(stssPayload[1:], idr)
	stss := fullBox("stss", 0, u32(stssPayload...))
	stsc := fullBox("stsc", 0, u32(1, 1, n, 1))
	sizes := []uint32{0, n}
	for _, sm := range samples {
		sizes = append(sizes, uint32(sm.size))
	}
	stsz := fullBox("stsz", 0, u32(sizes...))
	stco := fullBox("stco", 0, u32(1, chunkOff))
	return box("stbl", append(append(append(append(stsd, stts...), stss...), append(stsc, stsz...)...), stco...))
}

func box(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out, uint32(8+len(payload)))
	copy(out[4:], typ)
	copy(out[8:], payload)
	return out
}

func fullBox(typ string, ver byte, payload []byte) []byte {
	return box(typ, append([]byte{ver, 0, 0, 0}, payload...))
}

func u32(v ...uint32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.BigEndian.PutUint32(b[4*i:], x)
	}
	return b
}

func hdlrBox() []byte {
	p := append([]byte{0, 0, 0, 0}, []byte("mhlrvide")...)
	p = append(p, make([]byte, 12)...)
	return box("hdlr", append(p, 'v'))
}
