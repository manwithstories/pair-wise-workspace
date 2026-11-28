// Package remux 通过样本复制再封装 MP4：不转码，更新 chunk offset，
// 保留样本时间戳，输出前重建偏移并自校验。
package remux

import (
	"io"
	"os"

	"github.com/abema/go-mp4"

	"bcastq/internal/isobmff"
	"bcastq/internal/media"
)

// Remux 把源素材再封装到 dst（已创建的临时文件）。策略为两遍：
//  1. 复制 ftyp 与 mdat（样本字节原样拷贝，不转码），确定新 mdat 载荷起点；
//  2. 用 go-mp4 Writer 重建 moov，时间戳/样本计数盒原样 Marshal 保留，
//     仅 stco/co64 用新 mdat 起点重建（单 chunk 夹具为单条目；多 chunk
//     按累积样本尺寸逐条计算）。
//
// 调用方须已确认结构完整；损坏素材不会进入本函数。
func Remux(src *os.File, dst *os.File, res *isobmff.Result) media.Faults {
	track := res.VideoTrack()
	if track == nil {
		return media.Faults{media.NewFault(media.FaultArgument, "no video track to remux")}
	}
	// 第一遍：定位源 ftyp 与 mdat 盒。
	boxes, err := mp4.ExtractBoxes(src, nil, []mp4.BoxPath{
		{mp4.BoxTypeFtyp()},
		{mp4.BoxTypeMdat()},
	})
	if err != nil || len(boxes) < 2 {
		return media.Faults{media.NewFault(media.FaultIO, "locate ftyp/mdat: %v", err)}
	}
	var ftypBI, mdatBI *mp4.BoxInfo
	for _, b := range boxes {
		switch b.Type.String() {
		case "ftyp":
			ftypBI = b
		case "mdat":
			mdatBI = b
		}
	}
	if ftypBI == nil || mdatBI == nil {
		return media.Faults{media.NewFault(media.FaultBoxTruncated, "missing ftyp or mdat")}
	}
	// 复制 ftyp。
	if f := copyBox(src, dst, ftypBI); f != nil {
		return media.Faults{f}
	}
	// 复制 mdat 头 + 样本载荷，记录新载荷起点。
	mdatPayloadStart, f := copyMdat(src, dst, mdatBI)
	if f != nil {
		return media.Faults{f}
	}
	// 第二遍：重建 moov，重写偏移表。
	if f := rewriteMoov(src, dst, res, track, mdatPayloadStart); f != nil {
		return media.Faults{f}
	}
	return nil
}

// copyBox 原样复制一个完整盒（含头）。
func copyBox(src, dst *os.File, bi *mp4.BoxInfo) *media.Fault {
	if _, err := bi.SeekToStart(src); err != nil {
		return media.NewFault(media.FaultIO, "seek box: %v", err)
	}
	if _, err := io.CopyN(dst, src, int64(bi.Size)); err != nil {
		return media.NewFault(media.FaultIO, "copy box %s: %v", bi.Type, err)
	}
	return nil
}

// copyMdat 复制 mdat 头并原样拷贝样本载荷，返回新文件中的载荷起点。
func copyMdat(src, dst *os.File, bi *mp4.BoxInfo) (int64, *media.Fault) {
	header := make([]byte, bi.HeaderSize)
	if _, err := bi.SeekToStart(src); err != nil {
		return 0, media.NewFault(media.FaultIO, "seek mdat: %v", err)
	}
	if _, err := io.ReadFull(src, header); err != nil {
		return 0, media.NewFault(media.FaultIO, "read mdat header: %v", err)
	}
	if _, err := dst.Write(header); err != nil {
		return 0, media.NewFault(media.FaultIO, "write mdat header: %v", err)
	}
	payloadStart, err := dst.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, media.NewFault(media.FaultIO, "tell payload: %v", err)
	}
	payloadLen := int64(bi.Size - bi.HeaderSize)
	if _, err := io.CopyN(dst, src, payloadLen); err != nil {
		return 0, media.NewFault(media.FaultIO, "copy mdat payload: %v", err)
	}
	return payloadStart, nil
}
