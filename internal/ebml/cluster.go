package ebml

import (
	"strconv"

	"mediasync/internal/errrec"
)

// scanCluster decodes a cluster's children, including SimpleBlock and
// BlockGroup. For an unknown-size cluster the end is the next top-level cluster
// (or any other top-level element), located by walking valid child headers.
// It returns the offset at which top-level scanning should resume.
func (s *scanner) scanCluster(cl Element, regionEnd int64) int64 {
	clusterEnd := cl.End(regionEnd)
	if cl.Unknown {
		clusterEnd = s.findClusterEnd(cl.DataOffset, regionEnd)
	}
	s.sum.Clusters++
	var clusterTime int64
	pos := cl.DataOffset
	for pos < clusterEnd {
		if s.limitReached() {
			return clusterEnd
		}
		el, err := s.r.ElementAt(pos, clusterEnd)
		if err != nil || el.ID == IDCluster {
			// Damage inside the cluster or next cluster header reached.
			if err != nil {
				if s.sink.OnCluster != nil {
					_ = s.sink.OnCluster(el.Offset, clusterTime)
				}
				return pos
			}
			return pos
		}
		if el.Unknown {
			return pos
		}
		elemEnd := el.DataOffset + el.Size
		if elemEnd > clusterEnd {
			// Declared child runs past the cluster. Report and relocate.
			s.record(errrec.CatTruncatedElement, 0, -1, el.Offset,
				"cluster child exceeds cluster bounds", false)
			next, ok := s.resyncCluster(pos+1, regionEnd)
			if ok {
				s.sum.Resyncs++
			}
			return next
		}
		switch el.ID {
		case IDClusterTime:
			if b, err := s.r.ReadAt(el.DataOffset, el.Size); err == nil {
				if v, ok := uintValue(b); ok {
					clusterTime = int64(v)
				}
			}
		case IDSimpleBlock:
			if err := s.parseBlock(el, clusterTime, false, 0); err != nil {
				return clusterEnd
			}
		case IDBlockGroup:
			if err := s.parseBlockGroup(el, clusterTime); err != nil {
				return clusterEnd
			}
		case IDVoid, IDCRC32, IDPosition, IDPrevSize:
			// no block payload
		default:
			if !ClusterChildID(el.ID) {
				// A non-cluster child appears where a cluster child is expected.
				// Treat it as the start of the next top-level element.
				return pos
			}
		}
		pos = elemEnd
	}
	if s.sink.OnCluster != nil {
		_ = s.sink.OnCluster(cl.Offset, clusterTime)
	}
	return clusterEnd
}

// findClusterEnd walks valid cluster children from start and returns the offset
// of the first child header that is not part of the cluster.
func (s *scanner) findClusterEnd(start, limit int64) int64 {
	pos := start
	for pos < limit {
		el, err := s.r.ElementAt(pos, limit)
		if err != nil {
			return pos
		}
		if !ClusterChildID(el.ID) || el.Unknown {
			return pos
		}
		next := el.End(limit)
		if next <= pos || next > limit {
			return pos
		}
		pos = next
	}
	return pos
}

// parseBlock decodes a SimpleBlock (or a Block inside a BlockGroup).
func (s *scanner) parseBlock(el Element, clusterTime int64, inGroup bool, duration int64) error {
	if el.Size < 4 {
		s.record(errrec.CatBadBlock, 0, int64(s.sum.Blocks), el.Offset, "block payload too short", false)
		return nil
	}
	hdr, err := s.r.ReadAt(el.DataOffset, el.Size)
	if err != nil {
		s.record(errrec.CatBadBlock, 0, int64(s.sum.Blocks), el.Offset, err.Error(), false)
		return nil
	}
	track, tn, ok := decodeValueVINT(hdr)
	if !ok {
		s.record(errrec.CatBadBlock, 0, int64(s.sum.Blocks), el.Offset, "invalid track VINT", false)
		return nil
	}
	if len(hdr) < tn+3 {
		s.record(errrec.CatBadBlock, track, int64(s.sum.Blocks), el.Offset, "block header truncated", false)
		return nil
	}
	rel := int16(uint16(hdr[tn])<<8 | uint16(hdr[tn+1]))
	flags := hdr[tn+2]
	lacing := (flags >> 1) & 0x03
	if lacing != 0 {
		// Laced blocks are legal but the pipeline does not split them; report
		// the block once and keep the raw payload available for repackaging.
		s.record(errrec.CatBadBlock, track, int64(s.sum.Blocks), el.Offset, "laced block", false)
	}
	b := BlockRef{
		Track:       track,
		ClusterTime: clusterTime,
		RelTime:     rel,
		Keyframe:    !inGroup && flags&0x80 != 0,
		Laced:       lacing != 0,
		Offset:      el.Offset,
		DataOffset:  el.DataOffset,
		DataSize:    el.Size,
		Duration:    duration,
	}
	if err := s.emitBlock(b); err != nil {
		return err
	}
	if s.opts.CaptureTrack != 0 && track == s.opts.CaptureTrack && el.Size <= s.opts.MaxPayload && s.sink.OnPayload != nil {
		if err := s.sink.OnPayload(b, hdr); err != nil {
			return err
		}
	}
	return nil
}

// parseBlockGroup reads the Block child and optional BlockDuration, then emits
// one block reference.
func (s *scanner) parseBlockGroup(el Element, clusterTime int64) error {
	var blockEl *Element
	var duration int64
	end := el.DataOffset + el.Size
	pos := el.DataOffset
	for pos < end {
		child, err := s.r.ElementAt(pos, end)
		if err != nil || child.Unknown {
			break
		}
		childEnd := child.DataOffset + child.Size
		if childEnd > end {
			break
		}
		switch child.ID {
		case IDBlock:
			c := child
			blockEl = &c
		case IDBlockDuration:
			if b, err := s.r.ReadAt(child.DataOffset, child.Size); err == nil {
				if v, ok := uintValue(b); ok {
					duration = int64(v)
				}
			}
		}
		pos = childEnd
	}
	if blockEl == nil {
		s.record(errrec.CatBadBlock, 0, int64(s.sum.Blocks), el.Offset, "block group without block", false)
		return nil
	}
	return s.parseBlock(*blockEl, clusterTime, true, duration)
}

// resyncBytes caps how far resync will scan memory at once.
const resyncBytes = 64 << 10

// resync searches forward from from for the next cluster header. It reads the
// file in bounded chunks. It returns the cluster offset and true when one is
// found within limit.
func (s *scanner) resync(from, limit int64) (int64, bool) {
	off, ok := s.resyncOffset(from, limit, IDCluster)
	if !ok {
		return limit, false
	}
	s.sum.Resyncs++
	detail := "relocated to next cluster at " + strconv.FormatInt(off, 10)
	s.record(errrec.CatResync, 0, -1, from, detail, false)
	return off, true
}

func (s *scanner) resyncCluster(from, limit int64) (int64, bool) {
	off, ok := s.resyncOffset(from, limit, IDCluster)
	if !ok {
		return limit, false
	}
	return off, true
}

// resyncOffset scans for the 4-byte element ID within [from,limit).
func (s *scanner) resyncOffset(from, limit int64, id uint32) (int64, bool) {
	pat := [4]byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)}
	if from < 0 {
		from = 0
	}
	buf := make([]byte, resyncBytes)
	for base := from; base+4 <= limit; base += resyncBytes - 3 {
		n := int64(len(buf))
		if limit-base < n {
			n = limit - base
		}
		if n < 4 {
			return 0, false
		}
		chunk := buf[:n]
		if _, err := s.r.r.ReadAt(chunk, base); err != nil && int64(len(chunk)) < n {
			return 0, false
		}
		for i := 0; i+4 <= len(chunk); i++ {
			if chunk[i] == pat[0] && chunk[i+1] == pat[1] && chunk[i+2] == pat[2] && chunk[i+3] == pat[3] {
				cand := base + int64(i)
				if s.validClusterAt(cand, limit) {
					return cand, true
				}
			}
		}
		if n < int64(len(buf)) {
			break
		}
	}
	return 0, false
}

// validClusterAt checks that a candidate cluster header has a decodable size and
// at least one plausible child header.
func (s *scanner) validClusterAt(off, limit int64) bool {
	el, err := s.r.ElementAt(off, limit)
	if err != nil || el.ID != IDCluster {
		return false
	}
	if el.Unknown {
		return true
	}
	if el.DataOffset+el.Size > limit {
		return false
	}
	if el.Size < 4 {
		return false
	}
	child, err := s.r.ElementAt(el.DataOffset, limit)
	if err != nil {
		return false
	}
	return ClusterChildID(child.ID) || child.ID == IDSimpleBlock
}
