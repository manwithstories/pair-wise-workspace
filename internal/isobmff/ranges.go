package isobmff

import (
	"github.com/abema/go-mp4"

	"bcastq/internal/media"
)

// AVCLengthSize 从 avcC 原始载荷读出 NAL 长度前缀字节数（1/4）。
// 布局见 ISO 14496-15：第 4 字节低 2 位为 lengthSizeMinusOne。
func AVCLengthSize(avcC []byte) int {
	if len(avcC) < 5 {
		return 0
	}
	return int(avcC[4]&0x03) + 1
}

// chunkCount 返回 chunk offset 表条目数（stco 或 co64）。
func (t *Track) chunkCount() int {
	if t.Stco != nil {
		return len(t.Stco.ChunkOffset)
	}
	if t.Co64 != nil {
		return len(t.Co64.ChunkOffset)
	}
	return 0
}

func (t *Track) chunkOffset(i int) int64 {
	if t.Stco != nil {
		return int64(t.Stco.ChunkOffset[i])
	}
	return int64(t.Co64.ChunkOffset[i])
}

// sizeEntryCount 返回 stsz 实际描述的样本数（SampleSize!=0 时用 SampleCount）。
func (t *Track) sizeEntryCount() int {
	if t.Stsz == nil {
		return 0
	}
	if t.Stsz.SampleSize != 0 {
		return int(t.Stsz.SampleCount)
	}
	return len(t.Stsz.EntrySize)
}

func (t *Track) sampleSize(i int) uint32 {
	if t.Stsz.SampleSize != 0 {
		return t.Stsz.SampleSize
	}
	return t.Stsz.EntrySize[i]
}

// BuildSampleRanges 依据 stsc + stco/co64 + stsz 重建每样本文件字节范围，
// 任何计数/偏移非法都产生可复现故障，不做静默修正。
func (t *Track) BuildSampleRanges(mdats []MdatRegion, limits Limits) (media.Faults, []ByteRange) {
	var faults media.Faults
	nSizes := t.sizeEntryCount()
	if nSizes == 0 || nSizes > int(limits.MaxSamples) {
		faults = append(faults, media.NewFault(media.FaultSampleCountOOB,
			"stsz describes %d samples, limit %d", nSizes, limits.MaxSamples))
		return faults, nil
	}
	nChunks := t.chunkCount()
	if nChunks == 0 {
		faults = append(faults, media.NewFault(media.FaultSampleCountOOB,
			"missing chunk offset table"))
		return faults, nil
	}
	if t.Stsc == nil || len(t.Stsc.Entries) == 0 {
		faults = append(faults, media.NewFault(media.FaultSampleCountOOB,
			"missing or empty stsc"))
		return faults, nil
	}
	// 展开 stsc：得到每个 chunk 的样本数（条目 FirstChunk 为 1 基）。
	perChunk, f := expandStsc(t.Stsc, nChunks, nSizes, limits)
	if f != nil {
		return append(faults, f), nil
	}
	total := 0
	for _, c := range perChunk {
		total += c
	}
	if total != nSizes {
		faults = append(faults, media.NewFault(media.FaultSampleCountOOB,
			"stsc/stco expand to %d samples but stsz declares %d", total, nSizes))
		return faults, nil
	}
	ranges := make([]ByteRange, 0, nSizes)
	sampleIdx := 0
	for ci, spc := range perChunk {
		off := t.chunkOffset(ci)
		cur := off
		for j := 0; j < spc; j++ {
			sz := int64(t.sampleSize(sampleIdx))
			r := ByteRange{Start: cur, End: cur + sz}
			if !insideMdat(r, mdats) {
				faults = append(faults, media.NewFault(media.FaultSampleOffsetOOB,
					"sample %d bytes [%d,%d) outside any mdat payload", sampleIdx, r.Start, r.End).
					WithSample(sampleIdx).WithOffset(cur))
			}
			ranges = append(ranges, r)
			cur += sz
			sampleIdx++
		}
	}
	t.SampleRanges = ranges
	t.SampleCount = len(ranges)
	return faults, ranges
}

// expandStsc 把 stsc 运行长度条目展开为逐 chunk 样本数。
func expandStsc(stsc *mp4.Stsc, nChunks, nSamples int, limits Limits) ([]int, *media.Fault) {
	out := make([]int, nChunks)
	entryIdx := 0
	consumed := 0
	for ci := 0; ci < nChunks; ci++ {
		// 推进到覆盖当前 chunk（0 基）的条目。
		for entryIdx+1 < len(stsc.Entries) &&
			int(stsc.Entries[entryIdx+1].FirstChunk)-1 <= ci {
			entryIdx++
		}
		spc := int(stsc.Entries[entryIdx].SamplesPerChunk)
		if spc == 0 {
			return nil, media.NewFault(media.FaultSampleCountOOB,
				"stsc entry %d has zero samples_per_chunk", entryIdx)
		}
		out[ci] = spc
		consumed += spc
		if consumed > int(limits.MaxSamples) {
			return nil, media.NewFault(media.FaultLimitExceeded,
				"samples exceed limit %d while expanding stsc", limits.MaxSamples)
		}
	}
	if consumed < nSamples {
		return nil, media.NewFault(media.FaultSampleCountOOB,
			"stsc accounts for %d samples, stsz needs %d", consumed, nSamples)
	}
	return out, nil
}

func insideMdat(r ByteRange, mdats []MdatRegion) bool {
	for _, m := range mdats {
		if r.Start >= m.PayloadStart && r.End <= m.PayloadEnd {
			return true
		}
	}
	return false
}
