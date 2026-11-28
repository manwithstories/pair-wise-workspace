package ebml

import (
	"io"

	"github.com/clearliu/archivectl/clock"
)

// Block is one interleaved Matroska block after header decoding. Payload
// bytes are never copied into the Block; callers stream them through
// BlockReader when a hash or packetization actually needs them.
type Block struct {
	Track    uint32
	Timecode int16 // signed relative timecode in cluster ticks
	Flags    byte
	Keyframe bool
	// AbsOffset is the absolute stream offset of the block payload.
	AbsOffset int64
	Payload   int64 // payload length in bytes
}

// IsKeyframe decodes the Matroska SimpleBlock keyframe bit (0x80).
func IsKeyframe(flags byte) bool { return flags&0x80 != 0 }

// decodeBlockHeader parses the block header: track VINT, int16 relative
// timecode, flags octet. It returns the header length in bytes.
func decodeBlockHeader(raw []byte) (Block, int, error) {
	track, err := DecodeVINT(raw)
	if err != nil {
		return Block{}, 0, err
	}
	off := track.Width
	if len(raw) < off+3 {
		return Block{}, 0, clock.NewFault(clock.FaultInvalidInput, -1, "ebml",
			"block header truncated after track VINT")
	}
	tc := int16(uint16(raw[off])<<8 | uint16(raw[off+1]))
	flags := raw[off+2]
	return Block{
		Track:    uint32(track.Value),
		Timecode: tc,
		Flags:    flags,
		Keyframe: IsKeyframe(flags),
	}, off + 3, nil
}

// OpenBlockAt re-walks the block element header at elementOffset (the
// value recorded in BlockInfo.ElementOffset) and returns a streaming
// payload reader. All reads stay bounded by the enclosing parent.
func (r *Reader) OpenBlockAt(elementOffset int64) (*Block, *BlockReader, error) {
	saved := r.pos
	r.pos = elementOffset
	h, err := r.Next()
	if err != nil {
		r.pos = saved
		return nil, nil, err
	}
	return r.OpenBlock(h)
}

// BlockReader streams the payload of one block in fixed-size chunks
// without materializing it, satisfying the constant-memory constraint.
type BlockReader struct {
	r        *Reader
	offset   int64
	remaining int64
}

// OpenBlock positions a streaming reader over h's payload and returns the
// decoded block header.
func (r *Reader) OpenBlock(h *ElementHeader) (*Block, *BlockReader, error) {
	if !h.HasKnownSize() {
		return nil, nil, clock.NewFault(clock.FaultInvalidInput, h.DataOffset, "ebml",
			"block %s has unknown length", h.ID)
	}
	raw, err := r.readBytes(min(int(h.Size.Value), 8), h.DataOffset)
	if err != nil {
		return nil, nil, err
	}
	b, used, err := decodeBlockHeader(raw)
	if err != nil {
		return nil, nil, err
	}
	b.AbsOffset = h.DataOffset + int64(used)
	b.Payload = int64(h.Size.Value) - int64(used)
	if b.Payload < 0 {
		return nil, nil, clock.NewFault(clock.FaultInvalidInput, h.DataOffset, "ebml",
			"block smaller than its header")
	}
	br := &BlockReader{r: r, offset: b.AbsOffset, remaining: b.Payload}
	return &b, br, nil
}

// Read fills dst with up to len(dst) payload bytes and returns the number
// read plus an absolute offset for each chunk (needed for fault anchoring).
func (b *BlockReader) Read(dst []byte) (n int, atOffset int64, err error) {
	if b.remaining == 0 {
		return 0, b.offset, io.EOF
	}
	if int64(len(dst)) > b.remaining {
		dst = dst[:b.remaining]
	}
	if rerr := b.r.readAt(dst, b.offset); rerr != nil {
		return 0, b.offset, rerr
	}
	n = len(dst)
	atOffset = b.offset
	b.offset += int64(n)
	b.remaining -= int64(n)
	return n, atOffset, nil
}

// Summary is the streaming output of an archive walk. It captures only
// envelope data: block count per track, keyframe times and cluster
// boundaries, never payload bytes.
type Summary struct {
	TimecodeScale uint64
	Clusters      []ClusterInfo
	Blocks        []BlockInfo
	KeyframeTimes []clock.Nanosecond
}

// ClusterInfo marks one cluster and its absolute cluster timecode.
type ClusterInfo struct {
	Offset   int64
	Timecode int64 // cluster timecode in source ticks
}

// BlockInfo is the header-only record of one interleaved block.
type BlockInfo struct {
	Track         uint32
	At            clock.Nanosecond
	Keyframe      bool
	PayloadBytes  int64
	Offset        int64 // absolute payload offset
	ElementOffset int64 // absolute element-header offset
}

// WalkConfig tunes a streaming archive walk.
type WalkConfig struct {
	// ClockScale overrides the declared Matroska TimecodeScale when the
	// header cannot be read; zero means "use the declared/default scale".
	ClockScale uint64
}

// Walk streams the top-level segment, returning a header-only Summary and
// feeding every normalized block event into observe (may be nil). The
// first truncation or boundary violation stops the walk and reports the
// first missing offset.
func (r *Reader) Walk(cfg WalkConfig, observe func(clock.TrackEvent) error) (*Summary, error) {
	sum := &Summary{TimecodeScale: cfg.ClockScale}
	if sum.TimecodeScale == 0 {
		sum.TimecodeScale = clock.DefaultTimecodeScale
	}
	cl := clock.Clock{TimecodeScale: sum.TimecodeScale}
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch h.ID {
		case IDSegment, IDEBMLHeader:
			if err := r.walkContainer(h, cl, sum, observe); err != nil {
				return nil, err
			}
		default:
			if err := r.Skip(h); err != nil {
				return nil, err
			}
		}
	}
	return sum, nil
}

func (r *Reader) walkContainer(h *ElementHeader, cl clock.Clock, sum *Summary, observe func(clock.TrackEvent) error) error {
	cr, err := r.ChildReader(h)
	if err != nil {
		return err
	}
	for {
		ch, err := cr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch ch.ID {
		case IDSegmentInfo, IDTracks, IDTrackEntry, IDBlockGroup:
			if err := cr.walkContainer(ch, cl, sum, observe); err != nil {
				return err
			}
		case IDTimecodeScale:
			raw, perr := cr.Payload(ch)
			if perr != nil {
				return perr
			}
			sum.TimecodeScale = decodeUintBE(raw)
			cl.TimecodeScale = sum.TimecodeScale
		case IDCluster:
			if err := cr.walkCluster(ch, cl, sum, observe); err != nil {
				return err
			}
		case IDSimpleBlock, IDBlock:
			if err := cr.recordBlock(ch, 0, cl, sum, observe); err != nil {
				return err
			}
		default:
			if err := cr.Skip(ch); err != nil {
				return err
			}
		}
	}
	r.Advance(h)
	return nil
}

func (r *Reader) walkCluster(h *ElementHeader, cl clock.Clock, sum *Summary, observe func(clock.TrackEvent) error) error {
	cr, err := r.ChildReader(h)
	if err != nil {
		return err
	}
	clusterTC := int64(0)
	for {
		ch, err := cr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch ch.ID {
		case IDTimecode:
			raw, perr := cr.Payload(ch)
			if perr != nil {
				return perr
			}
			clusterTC = int64(decodeUintBE(raw))
			sum.Clusters = append(sum.Clusters, ClusterInfo{Offset: h.DataOffset, Timecode: clusterTC})
		case IDSimpleBlock, IDBlock:
			if err := cr.recordBlock(ch, clusterTC, cl, sum, observe); err != nil {
				return err
			}
		case IDBlockGroup:
			if err := cr.walkContainer(ch, cl, sum, observe); err != nil {
				return err
			}
		default:
			if err := cr.Skip(ch); err != nil {
				return err
			}
		}
	}
	r.Advance(h)
	return nil
}

func (r *Reader) recordBlock(h *ElementHeader, clusterTC int64, cl clock.Clock, sum *Summary, observe func(clock.TrackEvent) error) error {
	b, _, err := r.OpenBlock(h)
	if err != nil {
		return err
	}
	at := cl.ToNanos(clusterTC + int64(b.Timecode))
	info := BlockInfo{
		Track:         b.Track,
		At:            at,
		Keyframe:      b.Keyframe,
		PayloadBytes:  b.Payload,
		Offset:        b.AbsOffset,
		ElementOffset: h.DataOffset - int64(h.HeaderLen),
	}
	sum.Blocks = append(sum.Blocks, info)
	if b.Keyframe {
		sum.KeyframeTimes = append(sum.KeyframeTimes, at)
	}
	if observe != nil {
		if err := observe(clock.TrackEvent{Track: b.Track, At: at, Keyframe: b.Keyframe}); err != nil {
			return err
		}
	}
	r.Advance(h)
	return nil
}

func decodeUintBE(raw []byte) uint64 {
	var v uint64
	for _, b := range raw {
		v = v<<8 | uint64(b)
	}
	return v
}
