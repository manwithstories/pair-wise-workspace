// Package isobmff 负责 ISO BMFF/QuickTime 盒结构遍历与样本表解析。
// 输入受显式上限约束，未知盒按长度安全跳过，越界盒报告首个文件偏移。
package isobmff

import (
	"io"

	"github.com/abema/go-mp4"

	"bcastq/internal/media"
)

// DefaultLimits 是解析器默认硬上限，防止损坏/恶意素材耗尽内存。
var DefaultLimits = Limits{
	MaxDepth: 16, MaxBoxSize: 1 << 34, MaxFileSize: 1 << 36,
	MaxSamples: 1 << 24, MaxTableEntry: 1 << 24,
}

// Limits 集中声明所有解析期上限。
type Limits struct {
	MaxDepth      int
	MaxBoxSize    uint64
	MaxFileSize   uint64
	MaxSamples    uint32
	MaxTableEntry uint32
}

// MdatRegion 记录一个 mdat 盒的载荷字节范围。
type MdatRegion struct {
	BoxOffset    int64
	HeaderSize   uint64
	PayloadStart int64
	PayloadEnd   int64 // 声明的载荷结束位置；截断时可能超过实际 EOF
}

// Track 保存一条轨道解析出的结构化数据（样本表在 tables.go 填充）。
type Track struct {
	TrackID      uint32
	Timescale    uint32
	Handler      string // hdlr handler_type，视频轨为 "vide"
	Stts         *mp4.Stts
	Ctts         *mp4.Ctts
	Stss         *mp4.Stss
	Stsz         *mp4.Stsz
	Stsc         *mp4.Stsc
	Stco         *mp4.Stco
	Co64         *mp4.Co64
	Elst         *mp4.Elst
	AvcC         []byte // avcC 原始载荷
	SampleRanges []ByteRange
	SampleCount  int
}

// ByteRange 是样本在文件中的闭开字节区间。
type ByteRange struct{ Start, End int64 }

// Result 是一次盒遍历的产物。
type Result struct {
	Tracks []*Track
	Mdats  []MdatRegion
	Faults media.Faults
	Size   int64
}

// VideoTrack 返回第一条 vide 轨道；不存在时返回 nil。
func (r *Result) VideoTrack() *Track {
	for _, t := range r.Tracks {
		if t.Handler == "vide" {
			return t
		}
	}
	return nil
}

// Walk 执行带深度/尺寸限制的盒遍历；Result 始终非 nil，损坏也返回已解析部分。
func Walk(r io.ReadSeeker, limits Limits) (*Result, error) {
	size, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, media.NewFault(media.FaultIO, "seek end: %v", err)
	}
	if uint64(size) > limits.MaxFileSize {
		return nil, media.NewFault(media.FaultLimitExceeded, "file size %d exceeds limit %d", size, limits.MaxFileSize)
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, media.NewFault(media.FaultIO, "seek start: %v", err)
	}
	w := &walker{limits: limits, res: &Result{Size: size}, fileSize: size}
	if _, err := mp4.ReadBoxStructure(r, w.handle); err != nil &&
		!w.res.Faults.HasCode(media.FaultBoxTruncated) {
		// go-mp4 在截断输入上返回裸 error，归一化为带首个偏移的结构化故障。
		w.res.Faults = append(w.res.Faults, media.NewFault(media.FaultBoxTruncated,
			"box structure walk failed: %v", err).WithOffset(w.lastOffset))
	}
	return w.res, nil
}

type walker struct {
	limits     Limits
	res        *Result
	fileSize   int64
	lastOffset int64
	curTrack   *Track
}

// handle 是 go-mp4 回调；深度取 Path 长度，未知盒返回 nil 即安全跳过。
func (w *walker) handle(h *mp4.ReadHandle) (any, error) {
	bi := h.BoxInfo
	w.lastOffset = int64(bi.Offset)
	if depth := len(h.Path); depth > w.limits.MaxDepth {
		w.res.Faults = append(w.res.Faults, media.NewFault(media.FaultBoxDepthExceeded,
			"box %s nested depth %d exceeds limit %d", bi.Type, depth, w.limits.MaxDepth).
			WithOffset(int64(bi.Offset)))
		return nil, nil
	}
	if !bi.ExtendToEOF && bi.Size > w.limits.MaxBoxSize {
		w.res.Faults = append(w.res.Faults, media.NewFault(media.FaultLimitExceeded,
			"box %s size %d exceeds limit %d", bi.Type, bi.Size, w.limits.MaxBoxSize).
			WithOffset(int64(bi.Offset)))
		return nil, nil
	}
	if !bi.ExtendToEOF {
		if end := int64(bi.Offset + bi.Size); end > w.fileSize {
			w.res.Faults = append(w.res.Faults, media.NewFault(media.FaultBoxTruncated,
				"box %s declares end %d beyond file size %d", bi.Type, end, w.fileSize).
				WithOffset(int64(bi.Offset)))
			return nil, nil
		}
	}
	return w.dispatch(h)
}

// dispatch 按盒类型收集结构化数据，其余容器盒继续 Expand。
func (w *walker) dispatch(h *mp4.ReadHandle) (any, error) {
	switch h.BoxInfo.Type.String() {
	case "trak":
		w.curTrack = &Track{}
		w.res.Tracks = append(w.res.Tracks, w.curTrack)
		vals, err := h.Expand()
		w.curTrack = nil
		return vals, err
	case "mdat":
		bi := h.BoxInfo
		start := int64(bi.Offset + bi.HeaderSize)
		end := int64(bi.Offset + bi.Size)
		if bi.ExtendToEOF {
			end = w.fileSize
		}
		w.res.Mdats = append(w.res.Mdats, MdatRegion{
			BoxOffset: int64(bi.Offset), HeaderSize: bi.HeaderSize,
			PayloadStart: start, PayloadEnd: end,
		})
		return nil, nil
	case "mdhd":
		return w.readMdhd(h)
	case "hdlr":
		return w.readHdlr(h)
	case "stts", "ctts", "stss", "stsz", "stsc", "stco", "co64", "elst":
		return w.readTable(h)
	case "avcC":
		return w.readAvcC(h)
	default:
		return h.Expand()
	}
}
