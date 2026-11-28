package isobmff

import (
	"github.com/abema/go-mp4"

	"bcastq/internal/media"
)

func (w *walker) readMdhd(h *mp4.ReadHandle) (any, error) {
	box, _, err := h.ReadPayload()
	if err != nil {
		w.res.Faults = append(w.res.Faults, media.NewFault(media.FaultBoxTruncated,
			"mdhd payload: %v", err).WithOffset(int64(h.BoxInfo.Offset)))
		return nil, nil
	}
	mdhd, ok := box.(*mp4.Mdhd)
	if !ok {
		return nil, nil
	}
	if w.curTrack != nil {
		w.curTrack.Timescale = mdhd.Timescale
		if mdhd.Timescale == 0 {
			w.res.Faults = append(w.res.Faults, media.NewFault(media.FaultTimescaleInvalid,
				"zero timescale in mdhd").WithOffset(int64(h.BoxInfo.Offset)))
		}
	}
	return nil, nil
}

func (w *walker) readHdlr(h *mp4.ReadHandle) (any, error) {
	box, _, err := h.ReadPayload()
	if err != nil {
		w.res.Faults = append(w.res.Faults, media.NewFault(media.FaultBoxTruncated,
			"hdlr payload: %v", err).WithOffset(int64(h.BoxInfo.Offset)))
		return nil, nil
	}
	if hdlr, ok := box.(*mp4.Hdlr); ok && w.curTrack != nil {
		w.curTrack.Handler = string(hdlr.HandlerType[:])
	}
	return nil, nil
}

func (w *walker) readAvcC(h *mp4.ReadHandle) (any, error) {
	payload := make([]byte, h.BoxInfo.Size-h.BoxInfo.HeaderSize)
	n, err := h.ReadData(&sliceWriter{buf: payload})
	if err != nil || n != uint64(len(payload)) {
		w.res.Faults = append(w.res.Faults, media.NewFault(media.FaultBoxTruncated,
			"avcC short read n=%d want=%d: %v", n, len(payload), err).
			WithOffset(int64(h.BoxInfo.Offset)))
		return nil, nil
	}
	if w.curTrack != nil {
		w.curTrack.AvcC = payload
	}
	return nil, nil
}

// readTable 按类型把已校验的样本表挂到当前轨道。
func (w *walker) readTable(h *mp4.ReadHandle) (any, error) {
	box, _, err := h.ReadPayload()
	if err != nil {
		w.res.Faults = append(w.res.Faults, media.NewFault(media.FaultBoxTruncated,
			"%s payload: %v", h.BoxInfo.Type, err).WithOffset(int64(h.BoxInfo.Offset)))
		return nil, nil
	}
	if w.curTrack == nil {
		return nil, nil
	}
	t := w.curTrack
	switch p := box.(type) {
	case *mp4.Stts:
		t.Stts = p
	case *mp4.Ctts:
		t.Ctts = p
	case *mp4.Stss:
		t.Stss = p
	case *mp4.Stsz:
		t.Stsz = p
	case *mp4.Stsc:
		t.Stsc = p
	case *mp4.Stco:
		t.Stco = p
	case *mp4.Co64:
		t.Co64 = p
	case *mp4.Elst:
		t.Elst = p
	}
	w.checkTableCounts(h.BoxInfo, box)
	return nil, nil
}

// checkTableCounts 校验各表声明条目数不超过全局上限，防止损坏计数引发巨量分配。
func (w *walker) checkTableCounts(bi mp4.BoxInfo, box any) {
	var n uint32
	switch p := box.(type) {
	case *mp4.Stts:
		n = p.EntryCount
	case *mp4.Ctts:
		n = p.EntryCount
	case *mp4.Stss:
		n = p.EntryCount
	case *mp4.Stsc:
		n = p.EntryCount
	case *mp4.Stco:
		n = p.EntryCount
	case *mp4.Co64:
		n = p.EntryCount
	case *mp4.Stsz:
		if p.SampleCount > w.limits.MaxSamples {
			w.res.Faults = append(w.res.Faults, media.NewFault(media.FaultSampleCountOOB,
				"stsz sample_count=%d exceeds limit %d", p.SampleCount, w.limits.MaxSamples).
				WithOffset(int64(bi.Offset)))
		}
		return
	}
	if n > w.limits.MaxTableEntry {
		w.res.Faults = append(w.res.Faults, media.NewFault(media.FaultSampleCountOOB,
			"%s entry_count=%d exceeds limit %d", bi.Type, n, w.limits.MaxTableEntry).
			WithOffset(int64(bi.Offset)))
	}
}

// sliceWriter 把 ReadData 的输出按偏移顺序收集到给定字节切片。
type sliceWriter struct {
	buf []byte
	pos int
}

func (s *sliceWriter) Write(p []byte) (int, error) {
	if s.pos+len(p) > len(s.buf) {
		return 0, media.NewFault(media.FaultInvariant, "avcC buffer overflow")
	}
	copy(s.buf[s.pos:], p)
	s.pos += len(p)
	return len(p), nil
}
