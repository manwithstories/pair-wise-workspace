// Package avc 负责 AVC（H.264）样本的长度前缀 NAL 解析与 IDR 同步帧核验。
// 不解码画面，只做字节级结构性校验。
package avc

import (
	"encoding/binary"

	"bcastq/internal/media"
)

// MaxNALsPerSample 限制单样本内 NAL 单元数量，防止损坏前缀导致病态循环。
const MaxNALsPerSample = 1 << 16

// NALUnitTypeIDR 是 IDR 切片的 nal_unit_type。
const NALUnitTypeIDR = 5

// NALUnit 是样本内一个长度前缀 NAL 的核验结果。
type NALUnit struct {
	RelOffset  int    // 相对样本起点的字节偏移（指向长度前缀）
	DataOffset int    // NAL 数据（跳过前缀）相对样本起点的偏移
	Length     int    // NAL 数据字节数（不含长度前缀）
	Type       byte   // nal_unit_type（首字节低 5 位）
	RefIDC     byte   // nal_ref_idc
	IsIDR      bool   // type==5
	Forbidden  bool   // forbidden_zero_bit 被置 1
}

// SampleReport 是单样本的 AVC 核验结果。
type SampleReport struct {
	SampleIdx int
	NALs      []NALUnit
	HasIDR    bool
	Faults    media.Faults
}

// InspectSample 按 lengthSize（1..4，来自 avcC）解析样本的全部 NAL。
// 长度前缀越界、零长度、forbidden 位等都产生结构化故障，不修正数据。
func InspectSample(sampleIdx int, data []byte, lengthSize int) *SampleReport {
	rep := &SampleReport{SampleIdx: sampleIdx}
	if lengthSize < 1 || lengthSize > 4 {
		rep.Faults = append(rep.Faults, media.NewFault(media.FaultNALLengthInvalid,
			"unsupported NAL length size %d", lengthSize).WithSample(sampleIdx))
		return rep
	}
	pos := 0
	for pos < len(data) {
		if len(rep.NALs) >= MaxNALsPerSample {
			rep.Faults = append(rep.Faults, media.NewFault(media.FaultLimitExceeded,
				"more than %d NALs in sample %d", MaxNALsPerSample, sampleIdx).
				WithSample(sampleIdx).WithOffset(int64(pos)))
			return rep
		}
		if pos+lengthSize > len(data) {
			rep.Faults = append(rep.Faults, media.NewFault(media.FaultNALLengthInvalid,
				"sample %d NAL prefix at %d truncated (need %d bytes, have %d)",
				sampleIdx, pos, lengthSize, len(data)-pos).
				WithSample(sampleIdx).WithOffset(int64(pos)))
			return rep
		}
		nalLen := int(readPrefix(data[pos:pos+lengthSize]))
		dataOff := pos + lengthSize
		if nalLen == 0 {
			rep.Faults = append(rep.Faults, media.NewFault(media.FaultNALLengthInvalid,
				"sample %d has zero-length NAL at %d", sampleIdx, pos).
				WithSample(sampleIdx).WithOffset(int64(pos)))
			return rep
		}
		if dataOff+nalLen > len(data) {
			rep.Faults = append(rep.Faults, media.NewFault(media.FaultNALLengthInvalid,
				"sample %d NAL declares %d bytes at %d, exceeding sample size %d",
				sampleIdx, nalLen, pos, len(data)).
				WithSample(sampleIdx).WithOffset(int64(pos)))
			return rep
		}
		first := data[dataOff]
		u := NALUnit{
			RelOffset: pos, DataOffset: dataOff, Length: nalLen,
			Forbidden: first&0x80 != 0,
			RefIDC:    (first >> 5) & 0x03,
			Type:      first & 0x1f,
		}
		u.IsIDR = u.Type == NALUnitTypeIDR
		if u.Forbidden {
			rep.Faults = append(rep.Faults, media.NewFault(media.FaultNALLengthInvalid,
				"sample %d NAL at %d has forbidden_zero_bit set", sampleIdx, pos).
				WithSample(sampleIdx).WithOffset(int64(pos)))
		}
		if u.IsIDR {
			rep.HasIDR = true
		}
		rep.NALs = append(rep.NALs, u)
		pos = dataOff + nalLen
	}
	if pos != len(data) {
		rep.Faults = append(rep.Faults, media.NewFault(media.FaultNALLengthInvalid,
			"sample %d has %d trailing bytes outside NAL framing", sampleIdx, len(data)-pos).
			WithSample(sampleIdx).WithOffset(int64(pos)))
	}
	return rep
}

// readPrefix 按 1..4 字节大端读取长度前缀。
func readPrefix(b []byte) uint32 {
	switch len(b) {
	case 1:
		return uint32(b[0])
	case 2:
		return uint32(binary.BigEndian.Uint16(b))
	case 3:
		return uint32(b[0])<<16 | uint32(b[1])<<8 | uint32(b[2])
	default:
		return binary.BigEndian.Uint32(b)
	}
}

// SyncExpectation 描述 stss 对单样本的同步帧声明。
type SyncExpectation struct {
	SampleIdx  int
	DeclaredIDR bool // stss 中是否标记为同步帧
	FileOffset int64 // 样本文件起点，用于故障定位
	StartTicks int64 // 样本起点的公共时基时间
	EndTicks   int64
}

// VerifySyncFrames 对照 stss 声明核验实际 IDR。两个方向的冲突都报
// IDR_CONFLICT：声明 IDR 但样本无 IDR NAL，或未声明但样本含 IDR。
// 返回的故障携带样本时间与字节范围，可向 GOP 与输出区间传播。
func VerifySyncFrames(reports map[int]*SampleReport, expected []SyncExpectation) media.Faults {
	var faults media.Faults
	declared := make(map[int]bool, len(expected))
	for _, e := range expected {
		declared[e.SampleIdx] = e.DeclaredIDR
		rep, ok := reports[e.SampleIdx]
		if !ok {
			faults = append(faults, media.NewFault(media.FaultIDRConflict,
				"sample %d in stss has no AVC report", e.SampleIdx).
				WithSample(e.SampleIdx).WithOffset(e.FileOffset).
				WithInterval(e.StartTicks, e.EndTicks))
			continue
		}
		if e.DeclaredIDR && !rep.HasIDR {
			faults = append(faults, media.NewFault(media.FaultIDRConflict,
				"stss marks sample %d as sync but no IDR NAL found", e.SampleIdx).
				WithSample(e.SampleIdx).WithOffset(e.FileOffset).
				WithInterval(e.StartTicks, e.EndTicks))
		}
		if !e.DeclaredIDR && rep.HasIDR {
			faults = append(faults, media.NewFault(media.FaultIDRConflict,
				"sample %d contains IDR NAL but is absent from stss", e.SampleIdx).
				WithSample(e.SampleIdx).WithOffset(e.FileOffset).
				WithInterval(e.StartTicks, e.EndTicks))
		}
	}
	return faults
}
