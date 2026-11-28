package ebml

import (
	"math"

	"mediasync/internal/errrec"
)

// Info is the subset of the Segment Info element the pipeline needs.
type Info struct {
	TimecodeScale uint64  // nanoseconds per tick; defaults to 1,000,000
	Duration      float64 // duration in ticks, when present
	HasDuration   bool
	MuxingApp     string
	WritingApp    string
}

// Track is a decoded TrackEntry.
type Track struct {
	Number          uint64
	UID             uint64
	Type            uint8
	CodecID         string
	Name            string
	Language        string
	DefaultDuration uint64 // nanoseconds per frame, when declared
	Width           uint64
	Height          uint64
	SampleRate      float64
	Channels        uint64
	CodecPrivate    []byte
}

// BlockRef describes one Matroska block without holding its payload.
type BlockRef struct {
	Track       uint64
	ClusterTime int64 // cluster timecode in segment ticks
	RelTime     int16 // signed offset from ClusterTime
	Keyframe    bool
	Laced       bool
	Offset      int64 // absolute offset of the Block/SimpleBlock element header
	DataOffset  int64 // absolute offset of the block payload
	DataSize    int64
	Duration    int64 // block duration in ticks when declared, else 0
}

// Timecode returns the absolute block timecode in segment ticks.
func (b BlockRef) Timecode() int64 { return b.ClusterTime + int64(b.RelTime) }

// Sink receives scan events. Any callback may return an error to stop scanning.
type Sink struct {
	OnInfo    func(Info) error
	OnTrack   func(Track) error
	OnCluster func(offset, timecode int64) error
	OnBlock   func(BlockRef) error
	// OnPayload is called for blocks belonging to a captured track and whose
	// payload fits within Options.MaxPayload.
	OnPayload func(BlockRef, []byte) error
}

// Options bound scanner work and select payload capture.
type Options struct {
	// Source is copied into emitted error records, normally the camera name.
	Source string
	// MaxPayload caps payload materialisation; defaults to 8 KiB.
	MaxPayload int64
	// MaxGroupBytes caps the total BlockGroup payload we are willing to read.
	MaxGroupBytes int64
	// MaxBlocks stops scanning once this many blocks were emitted; 0 means no
	// limit. Reaching the limit is reported as a non-fatal error record.
	MaxBlocks int
	// CaptureTrack selects a track whose block payloads are passed to
	// Sink.OnPayload. Zero disables payload capture.
	CaptureTrack uint64
}

// Summary reports what a scan observed.
type Summary struct {
	Info        Info
	HaveInfo    bool
	Tracks      []Track
	Clusters    int
	Blocks      int
	BlockCounts map[uint64]int
	Errors      errrec.List
	// Resyncs counts how often the scanner relocated to a valid cluster after
	// damage.
	Resyncs int
}

type scanner struct {
	r      *Reader
	opts   Options
	sink   Sink
	sum    Summary
	blocks int
}

// Scan walks the container, tolerating unknown-size Segment/Cluster elements,
// truncated tails and out-of-bounds declared sizes. Structural damage produces
// records in Summary.Errors and a best-effort relocation to the next cluster.
// Only a missing EBML header or Segment makes the returned summary fatal.
func Scan(r *Reader, sink Sink, opts Options) Summary {
	if opts.MaxPayload <= 0 {
		opts.MaxPayload = 8 << 10
	}
	if opts.MaxGroupBytes <= 0 {
		opts.MaxGroupBytes = 1 << 20
	}
	s := &scanner{r: r, opts: opts, sink: sink}
	s.sum.BlockCounts = map[uint64]int{}
	s.run()
	return s.sum
}

func (s *scanner) record(category string, track uint64, block, offset int64, detail string, fatal bool) {
	rec := s.sum.Errors.Add("ebml", category, s.opts.Source, track, block, offset, detail)
	if fatal {
		s.sum.Errors[len(s.sum.Errors)-1].Fatal = true
	}
	_ = rec
}

func (s *scanner) run() {
	end := s.r.Size()
	if end < 4 {
		s.record(errrec.CatTruncatedElement, 0, -1, 0, "file shorter than EBML header", true)
		return
	}
	pos := int64(0)
	el, err := s.r.ElementAt(pos, end)
	if err != nil || el.ID != IDEBML {
		off := pos
		if err != nil {
			off = errOffset(err)
		}
		s.record(errrec.CatBadElementID, 0, -1, off, "missing EBML header", true)
		return
	}
	pos = el.End(end)
	if pos >= end {
		s.record(errrec.CatTruncatedElement, 0, -1, el.Offset, "EBML header truncated", true)
		return
	}
	seg, ok := s.findSegment(pos, end)
	if !ok {
		s.record(errrec.CatNoMetadata, 0, -1, pos, "no Segment element", true)
		return
	}
	segEnd := end
	if !seg.Unknown {
		declared := seg.DataOffset + seg.Size
		if declared > end {
			// The first detectable fault is the declared segment end that runs
			// past EOF. Scanning continues inside the available bytes so later
			// clusters can still be recovered.
			s.record(errrec.CatTruncatedElement, 0, -1, seg.Offset,
				"segment size exceeds file length", false)
		} else {
			segEnd = declared
		}
	}
	s.scanTopLevel(seg.DataOffset, segEnd)
}

// findSegment walks top-level elements after the EBML header until Segment.
func (s *scanner) findSegment(pos, end int64) (Element, bool) {
	for pos < end {
		el, err := s.r.ElementAt(pos, end)
		if err != nil {
			return Element{}, false
		}
		if el.ID == IDSegment {
			return el, true
		}
		next := el.End(end)
		if next <= pos {
			return Element{}, false
		}
		pos = next
	}
	return Element{}, false
}

func (s *scanner) scanTopLevel(pos, end int64) {
	for pos < end {
		if s.limitReached() {
			return
		}
		el, err := s.r.ElementAt(pos, end)
		if err != nil {
			s.record(errrec.CatBadElementID, 0, -1, errOffset(err), err.Error(), false)
			next, ok := s.resync(pos+1, end)
			if !ok {
				return
			}
			pos = next
			continue
		}
		if el.Unknown {
			switch el.ID {
			case IDCluster:
				pos = s.scanCluster(el, end)
			default:
				// An unknown-size element we cannot bound. Record it and look
				// for the next cluster.
				s.record(errrec.CatUnknownSize, 0, -1, el.Offset, "unknown-size top-level element", false)
				next, ok := s.resync(el.DataOffset, end)
				if !ok {
					return
				}
				pos = next
			}
			continue
		}
		elemEnd := el.DataOffset + el.Size
		if elemEnd > end {
			s.record(errrec.CatTruncatedElement, 0, -1, el.Offset,
				"element size exceeds enclosing segment", false)
			if el.ID == IDCluster {
				pos = s.scanCluster(el, end)
				continue
			}
			next, ok := s.resync(el.DataOffset, end)
			if !ok {
				return
			}
			pos = next
			continue
		}
		switch el.ID {
		case IDCluster:
			pos = s.scanCluster(el, end)
			continue
		case IDInfo:
			s.parseInfo(el)
		case IDTracks:
			s.parseTracks(el)
		}
		if elemEnd <= pos {
			return
		}
		pos = elemEnd
	}
}

func (s *scanner) limitReached() bool {
	if s.opts.MaxBlocks > 0 && s.blocks >= s.opts.MaxBlocks {
		s.record(errrec.CatLimit, 0, -1, -1, "block scan limit reached", false)
		return true
	}
	return false
}

func (s *scanner) emitBlock(b BlockRef) error {
	if s.sink.OnBlock != nil {
		if err := s.sink.OnBlock(b); err != nil {
			return err
		}
	}
	s.sum.Blocks++
	s.sum.BlockCounts[b.Track]++
	s.blocks++
	return nil
}

func errOffset(err error) int64 {
	if e, ok := err.(*Error); ok {
		return e.Offset
	}
	return -1
}

// uintValue decodes a bounded unsigned integer payload of 1..8 bytes.
func uintValue(b []byte) (uint64, bool) {
	if len(b) == 0 || len(b) > 8 {
		return 0, false
	}
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v, true
}

// floatValue decodes a 4 or 8 byte IEEE float.
func floatValue(b []byte) (float64, bool) {
	switch len(b) {
	case 4:
		v, ok := uintValue(b)
		if !ok {
			return 0, false
		}
		return float64(math.Float32frombits(uint32(v))), true
	case 8:
		v, ok := uintValue(b)
		if !ok {
			return 0, false
		}
		return math.Float64frombits(v), true
	}
	return 0, false
}
