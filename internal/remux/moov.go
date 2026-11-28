package remux

import (
	"os"

	"github.com/abema/go-mp4"

	"bcastq/internal/isobmff"
	"bcastq/internal/media"
)

// rewriteMoov 在 dst 当前位置重建 moov：保留时间戳与样本计数，仅把
// chunk offset 重写到新 mdat 载荷起点。
func rewriteMoov(src, dst *os.File, res *isobmff.Result, track *isobmff.Track, mdatPayloadStart int64) *media.Fault {
	moovBoxes, err := mp4.ExtractBox(src, nil, mp4.BoxPath{mp4.BoxTypeMoov()})
	if err != nil || len(moovBoxes) == 0 {
		return media.NewFault(media.FaultIO, "locate moov: %v", err)
	}
	w := mp4.NewWriter(dst)
	var walkFault *media.Fault
	handler := func(h *mp4.ReadHandle) (any, error) {
		if walkFault != nil {
			return nil, nil
		}
		if ff := emitBox(w, h, track, mdatPayloadStart); ff != nil {
			walkFault = ff
			return nil, ff
		}
		return nil, nil
	}
	if _, err := mp4.ReadBoxStructureFromInternal(src, moovBoxes[0], handler); err != nil && walkFault == nil {
		return media.NewFault(media.FaultIO, "rebuild moov: %v", err)
	}
	return walkFault
}

// emitBox 把源盒写入 Writer：容器开盒后递归，叶子盒按类型处理。
func emitBox(w *mp4.Writer, h *mp4.ReadHandle, track *isobmff.Track, mdatPayloadStart int64) *media.Fault {
	bi := h.BoxInfo
	type4 := bi.Type.String()
	if remuxContainer(type4) {
		if _, err := w.StartBox(&mp4.BoxInfo{Type: bi.Type}); err != nil {
			return media.NewFault(media.FaultIO, "start %s: %v", type4, err)
		}
		if _, err := h.Expand(); err != nil {
			return media.NewFault(media.FaultIO, "expand %s: %v", type4, err)
		}
		if _, err := w.EndBox(); err != nil {
			return media.NewFault(media.FaultIO, "end %s: %v", type4, err)
		}
		return nil
	}
	switch type4 {
	case "stco":
		return writeStco(w, track, mdatPayloadStart)
	case "co64":
		return writeCo64(w, track, mdatPayloadStart)
	default:
		return copyLeaf(w, h)
	}
}

// copyLeaf 通过 Writer 开盒并把源载荷字节直接拷入（avcC/stsd/stts 等原样保留）。
func copyLeaf(w *mp4.Writer, h *mp4.ReadHandle) *media.Fault {
	bi := h.BoxInfo
	if _, err := w.StartBox(&mp4.BoxInfo{Type: bi.Type}); err != nil {
		return media.NewFault(media.FaultIO, "start leaf %s: %v", bi.Type, err)
	}
	if _, err := h.ReadData(w); err != nil {
		return media.NewFault(media.FaultIO, "copy leaf payload %s: %v", bi.Type, err)
	}
	if _, err := w.EndBox(); err != nil {
		return media.NewFault(media.FaultIO, "end leaf %s: %v", bi.Type, err)
	}
	return nil
}

// writeStco 用新 mdat 起点重建 32 位偏移表（多 chunk 按样本尺寸累积）。
func writeStco(w *mp4.Writer, track *isobmff.Track, mdatPayloadStart int64) *media.Fault {
	offsets := computeOffsets(track, mdatPayloadStart)
	stco := &mp4.Stco{
		FullBox:     mp4.FullBox{},
		EntryCount:  uint32(len(offsets)),
		ChunkOffset: make([]uint32, len(offsets)),
	}
	for i, o := range offsets {
		if o > int64(^uint32(0)) {
			return media.NewFault(media.FaultLimitExceeded, "chunk offset %d overflows stco", o)
		}
		stco.ChunkOffset[i] = uint32(o)
	}
	return marshalBox(w, mp4.BoxTypeStco(), stco)
}

// writeCo64 用新 mdat 起点重建 64 位偏移表。
func writeCo64(w *mp4.Writer, track *isobmff.Track, mdatPayloadStart int64) *media.Fault {
	offsets := computeOffsets(track, mdatPayloadStart)
	co64 := &mp4.Co64{
		FullBox:     mp4.FullBox{},
		EntryCount:  uint32(len(offsets)),
		ChunkOffset: make([]uint64, len(offsets)),
	}
	for i, o := range offsets {
		co64.ChunkOffset[i] = uint64(o)
	}
	return marshalBox(w, mp4.BoxTypeCo64(), co64)
}

// computeOffsets 依据 stsc 样本分布与 stsz 尺寸，从新 mdat 载荷起点逐
// chunk 计算偏移。
func computeOffsets(track *isobmff.Track, mdatPayloadStart int64) []int64 {
	nChunks := 0
	if track.Stco != nil {
		nChunks = len(track.Stco.ChunkOffset)
	} else if track.Co64 != nil {
		nChunks = len(track.Co64.ChunkOffset)
	}
	offsets := make([]int64, nChunks)
	cur := mdatPayloadStart
	sampleIdx := 0
	entryIdx := 0
	for ci := 0; ci < nChunks; ci++ {
		offsets[ci] = cur
		for entryIdx+1 < len(track.Stsc.Entries) &&
			int(track.Stsc.Entries[entryIdx+1].FirstChunk)-1 <= ci {
			entryIdx++
		}
		spc := int(track.Stsc.Entries[entryIdx].SamplesPerChunk)
		for k := 0; k < spc; k++ {
			cur += int64(trackSampleSize(track, sampleIdx))
			sampleIdx++
		}
	}
	return offsets
}

func trackSampleSize(track *isobmff.Track, i int) uint32 {
	if track.Stsz.SampleSize != 0 {
		return track.Stsz.SampleSize
	}
	return track.Stsz.EntrySize[i]
}

func marshalBox(w *mp4.Writer, typ mp4.BoxType, payload mp4.IImmutableBox) *media.Fault {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: typ}); err != nil {
		return media.NewFault(media.FaultIO, "start %s: %v", typ, err)
	}
	if _, err := mp4.Marshal(w, payload, mp4.Context{}); err != nil {
		return media.NewFault(media.FaultIO, "marshal %s: %v", typ, err)
	}
	if _, err := w.EndBox(); err != nil {
		return media.NewFault(media.FaultIO, "end %s: %v", typ, err)
	}
	return nil
}

func remuxContainer(t string) bool {
	switch t {
	case "moov", "trak", "mdia", "minf", "stbl", "stsd", "avc1", "edts", "udta", "dinf":
		return true
	}
	return false
}
