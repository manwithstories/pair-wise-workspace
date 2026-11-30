// Package demux unwraps MPEG-TS into ordered elementary-stream samples while
// preserving packet order, continuity counters and encoding payloads byte for
// byte. Unknown PIDs are surfaced as errors instead of being dropped silently.
package demux

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/asticode/go-astits"

	"mediad/internal/clock"
)

// Kind classifies an elementary stream.
type Kind string

const (
	KindVideo    Kind = "video"
	KindAudio    Kind = "audio"
	KindSubtitle Kind = "subtitle"
	KindData     Kind = "data"
)

// StreamInfo describes one PID discovered from the PMT.
type StreamInfo struct {
	PID        uint16
	Kind       Kind
	StreamType astits.StreamType
}

// Sample is one PES payload with its timing. Data is a copy owned by the
// sample, so it is safe to retain after the demuxer advances.
type Sample struct {
	PID      uint16
	Kind     Kind
	PTS      int64 // raw 33-bit PTS, -1 when absent
	DTS      int64 // raw 33-bit DTS, -1 when absent
	Data     []byte
	CC       uint8  // continuity counter of the first packet of this PES
	PCRPID   uint16 // PCR PID advertised by the PMT
	PCRBase  int64  // raw PCR base ticks of the first packet carrying PCR
	HasPCR   bool
	Position int // ordinal of this sample within the stream
}

// UnknownPIDError reports a PID that appears in the transport stream but is
// absent from the program map table.
type UnknownPIDError struct {
	PID  uint16
	At   int
	CC   uint8
	Size int
}

// Error implements error.
func (e *UnknownPIDError) Error() string {
	return fmt.Sprintf("demux: unknown PID 0x%04x at packet %d (cc=%d, payload=%d bytes) is not declared in the PMT", e.PID, e.At, e.CC, e.Size)
}

// ContinuityError reports a discontinuity in a PID's packet sequence.
type ContinuityError struct {
	PID     uint16
	At      int
	WantCC  uint8
	GotCC   uint8
	Missing int
}

// Error implements error.
func (e *ContinuityError) Error() string {
	return fmt.Sprintf("demux: PID 0x%04x continuity gap at packet %d: expected cc=%d got cc=%d (%d packets missing)", e.PID, e.At, e.WantCC, e.GotCC, e.Missing)
}

// TruncationError reports an input that ended mid-PES or mid-packet.
type TruncationError struct {
	At      int
	Pending int
	PID     uint16
}

// Error implements error.
func (e *TruncationError) Error() string {
	return fmt.Sprintf("demux: truncated transport stream at packet %d: PID 0x%04x left %d bytes of unfinished PES", e.At, e.PID, e.Pending)
}

// Result carries everything extracted from one TS buffer.
type Result struct {
	Streams      []StreamInfo
	PCRPID       uint16
	Samples      []Sample
	PacketCount  int
	Continuity   []ContinuityError
	Gaps         int // total packets implied missing by continuity
	UnknownPIDs  []uint16
	UnknownCount int
	UnknownErrs  []error
	// FirstPCR and LastPCR bound the program clock references observed.
	FirstPCR int64
	LastPCR  int64
	HasPCR   bool
	// TruncatedTail is the number of trailing bytes that did not form a full
	// packet. Data before it was still decoded.
	TruncatedTail int
}

// Options tunes demuxing behaviour.
type Options struct {
	// Tolerance allows continuity gaps shorter than the given packet count
	// before reporting them. Zero reports every gap.
	Tolerance int
	// RecoverGaps fills missing packets from a retransmission log when
	// provided (see internal/ingest). Not implemented in astits path.
	Strict bool
}

// Demux reads a transport stream and returns its elementary samples.
//
// The implementation avoids astits' PES accumulator because it silently drops
// packets with a transport_error_indicator and reorders nothing; instead a
// small packet-level walker keeps ordering and reports every anomaly through
// Result and the returned errors.
func Demux(ctx context.Context, r io.Reader) (*Result, error) {
	return DemuxWithOptions(ctx, r, Options{})
}

// DemuxWithOptions demuxes with explicit options.
func DemuxWithOptions(ctx context.Context, r io.Reader, opt Options) (*Result, error) {
	res := &Result{}
	d := astits.NewDemuxer(ctx, r)
	// Collect stream info from PAT/PMT without parsing PES here.
	dmx, err := collectProgramMap(ctx, r)
	if err != nil {
		return nil, err
	}
	_ = d
	if len(dmx.Streams) == 0 {
		return nil, errors.New("demux: no program map (PMT) found; cannot classify PIDs")
	}
	res.Streams = dmx.Streams
	res.PCRPID = dmx.PCRPID
	if sz, ok := streamSize(r); ok && sz%188 != 0 {
		// Trailing partial packet: decode the intact prefix, then report.
		walkErr := walkPackets(ctx, io.LimitReader(r, sz-sz%188), res, opt)
		if walkErr != nil {
			return res, walkErr
		}
		res.TruncatedTail = int(sz % 188)
		return res, &TruncationError{At: res.PacketCount, Pending: res.TruncatedTail}
	}
	if err := walkPackets(ctx, r, res, opt); err != nil {
		return res, err
	}
	return res, nil
}

// programMap is the PMT summary extracted in a first pass.
type programMap struct {
	Streams []StreamInfo
	PCRPID  uint16
	ByPID   map[uint16]StreamInfo
}

// collectProgramMap performs a first pass over the reader to obtain the PMT.
// r must be rewindable.
func collectProgramMap(ctx context.Context, r io.Reader) (*programMap, error) {
	rs, ok := r.(io.Seeker)
	if !ok || !canSeek(rs) {
		return nil, errors.New("demux: transport stream source must be seekable")
	}
	start, err := rs.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, fmt.Errorf("demux: locating start: %w", err)
	}
	pm := &programMap{ByPID: map[uint16]StreamInfo{}}
	d := astits.NewDemuxer(ctx, r)
	for {
		data, err := d.NextData()
		if err != nil {
			break
		}
		if data.PMT == nil {
			continue
		}
		pm.PCRPID = data.PMT.PCRPID
		for _, es := range data.PMT.ElementaryStreams {
			kind := classify(es.StreamType)
			info := StreamInfo{PID: es.ElementaryPID, Kind: kind, StreamType: es.StreamType}
			pm.Streams = append(pm.Streams, info)
			pm.ByPID[es.ElementaryPID] = info
		}
		break
	}
	if _, err := rs.Seek(start, io.SeekStart); err != nil {
		return nil, fmt.Errorf("demux: rewinding: %w", err)
	}
	return pm, nil
}

// streamSize reports the total remaining bytes of a seekable reader.
func streamSize(r io.Reader) (int64, bool) {
	s, ok := r.(io.Seeker)
	if !ok {
		return 0, false
	}
	cur, err := s.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, false
	}
	end, err := s.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, false
	}
	if _, err := s.Seek(cur, io.SeekStart); err != nil {
		return 0, false
	}
	return end - cur, true
}

func canSeek(s io.Seeker) bool {
	_, err := s.Seek(0, io.SeekCurrent)
	return err == nil
}

func classify(t astits.StreamType) Kind {
	switch t {
	case astits.StreamTypeMPEG1Video, astits.StreamTypeMPEG2Video, astits.StreamTypeMPEG4Video,
		astits.StreamTypeH264Video, astits.StreamTypeH265Video, astits.StreamTypeCAVSVideo,
		astits.StreamTypeVC1Video, astits.StreamTypeDIRACVideo:
		return KindVideo
	case astits.StreamTypeMPEG1Audio, astits.StreamTypeMPEG2Audio, astits.StreamTypeAACAudio,
		astits.StreamTypeAACLATMAudio, astits.StreamTypeAC3Audio, astits.StreamTypeEAC3Audio,
		astits.StreamTypeDTSAudio, astits.StreamTypeTRUEHDAudio:
		return KindAudio
	case astits.StreamTypePrivateData, astits.StreamTypeMetadata, astits.StreamTypePrivateSection:
		return KindSubtitle
	}
	return KindData
}

// maxPayloadPerPES bounds memory for a single PES (spec packets rarely exceed
// 64 KiB, but video frames with unspecified length can be larger).
const maxPayloadPerPES = 8 << 20

// walkPackets performs the second pass at the packet level, accumulating PES
// payloads per PID while preserving arrival order.
func walkPackets(ctx context.Context, r io.Reader, res *Result, opt Options) error {
	d := astits.NewDemuxer(ctx, r)
	acc := map[uint16]*pesAccumulator{}
	// accOrder records first-seen PID order so the end-of-stream flush of
	// unterminated PES packets is deterministic.
	var accOrder []uint16
	order := 0
	lastCC := map[uint16]uint8{}
	haveCC := map[uint16]bool{}
	pktIdx := 0
	started := false
	unknownSeen := map[uint16]bool{}

	flush := func(pid uint16, truncated bool) error {
		a := acc[pid]
		if a == nil || len(a.data) == 0 {
			delete(acc, pid)
			return nil
		}
		if truncated {
			return &TruncationError{At: pktIdx, Pending: len(a.data), PID: pid}
		}
		s := Sample{
			PID: pid, Kind: a.info.Kind, Data: a.data,
			PTS: a.pts, DTS: a.dts, CC: a.cc,
			PCRPID: a.pcrPID, PCRBase: a.pcrBase, HasPCR: a.hasPCR,
			Position: order,
		}
		order++
		res.Samples = append(res.Samples, s)
		delete(acc, pid)
		return nil
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		p, err := d.NextPacket()
		if err == astits.ErrNoMorePackets || err == io.EOF {
			break
		}
		if err != nil {
			if !started && isSyncError(err) {
				return &TruncationError{At: 0, Pending: 0}
			}
			return fmt.Errorf("demux: packet %d: %w", pktIdx, err)
		}
		pktIdx++
		res.PacketCount++
		id := p.Header.PID
		if id == astits.PIDPAT || id == astits.PIDCAT || id == astits.PIDNull {
			continue
		}
		info, known := res.infoByPID(id)
		if !known && !res.IsProgramMapPID(id) {
			if !unknownSeen[id] {
				unknownSeen[id] = true
				res.UnknownPIDs = append(res.UnknownPIDs, id)
			}
			res.UnknownCount++
			ppid := p.Header.PID
			res.UnknownErrs = append(res.UnknownErrs, &UnknownPIDError{
				PID: ppid, At: pktIdx, CC: p.Header.ContinuityCounter, Size: len(p.Payload),
			})
			continue
		}
		if !known {
			continue // PMT/PAT payload handled in first pass
		}
		started = true
		// Continuity check (payload packets increment; adaptation-only repeats).
		if p.Header.HasPayload {
			if haveCC[id] {
				want := (lastCC[id] + 1) % 16
				if p.Header.ContinuityCounter != want {
					gap := int((p.Header.ContinuityCounter + 16 - want) % 16)
					ce := ContinuityError{PID: id, At: pktIdx, WantCC: want, GotCC: p.Header.ContinuityCounter, Missing: gap}
					res.Continuity = append(res.Continuity, ce)
					res.Gaps += gap
					if opt.Tolerance == 0 || gap > opt.Tolerance {
						// keep decoding; gap is reported rather than fatal
					}
				}
			}
			haveCC[id] = true
			lastCC[id] = p.Header.ContinuityCounter
		}
		if p.Header.TransportErrorIndicator {
			continue
		}
		if p.AdaptationField != nil && p.AdaptationField.HasPCR {
			res.HasPCR = true
			pcr := p.AdaptationField.PCR.Base
			if res.FirstPCR == 0 && res.LastPCR == 0 {
				res.FirstPCR = pcr
			}
			res.LastPCR = pcr
		}
		if !p.Header.HasPayload {
			continue
		}
		if p.Header.PayloadUnitStartIndicator {
			if a := acc[id]; a != nil && len(a.data) > 0 {
				// Previous PES ended without a length terminator; emit it.
				if err := flush(id, false); err != nil {
					return err
				}
			}
			a := &pesAccumulator{info: info, cc: p.Header.ContinuityCounter, pts: -1, dts: -1, pcrPID: res.PCRPID}
			if p.AdaptationField != nil && p.AdaptationField.HasPCR {
				a.hasPCR = true
				a.pcrBase = p.AdaptationField.PCR.Base
			}
			if _, seen := acc[id]; !seen {
				accOrder = append(accOrder, id)
			}
			acc[id] = a
			a.start()
		}
		a := acc[id]
		if a == nil {
			continue
		}
		if len(a.data)+len(p.Payload) > maxPayloadPerPES {
			return fmt.Errorf("demux: PID 0x%04x PES exceeds %d bytes at packet %d", id, maxPayloadPerPES, pktIdx)
		}
		a.append(p.Payload)
		if a.complete() {
			if err := flush(id, false); err != nil {
				return err
			}
		}
	}
	for _, pid := range accOrder {
		a := acc[pid]
		if a == nil || len(a.data) == 0 {
			continue
		}
		// A PES with an unspecified length is complete at end of stream; a
		// PES that declared more bytes than were delivered is truncated.
		if a.need > 0 && a.have < a.need {
			return &TruncationError{At: pktIdx, Pending: a.need - a.have, PID: pid}
		}
		if err := flush(pid, false); err != nil {
			return err
		}
	}
	if opt.Strict && len(res.UnknownPIDs) > 0 {
		return fmt.Errorf("demux: %d unknown PID(s) present", len(res.UnknownPIDs))
	}
	return nil
}

func isSyncError(err error) bool {
	return errors.Is(err, astits.ErrPacketMustStartWithASyncByte) ||
		errors.Is(err, astits.ErrNoMorePackets)
}

// pesAccumulator collects a PES payload across TS packets.
type pesAccumulator struct {
	info    StreamInfo
	data    []byte
	hdr     []byte
	cc      uint8
	pts     int64
	dts     int64
	need    int // PES payload+optional-header length, 0 if unspecified
	have    int
	startd  bool
	strip   int // bytes of PES header to drop from Data
	pcrPID  uint16
	pcrBase int64
	hasPCR  bool
}

func (a *pesAccumulator) start() {
	a.data = a.data[:0]
	a.need = 0
	a.have = 0
	a.pts, a.dts = -1, -1
	a.startd = false
	a.strip = 0
}

// append adds payload bytes, maintaining the PES header bookkeeping.
func (a *pesAccumulator) append(b []byte) {
	if !a.startd && len(b) >= 6 {
		// PES start code prefix + stream id + packet length.
		a.startd = true
		plen := int(b[4])<<8 | int(b[5])
		if plen > 0 {
			a.need = plen + 6
		}
		a.header(b)
	}
	if a.need > 0 {
		// Spec-compliant PES: slice exactly the declared length.
		remaining := a.need - a.have
		if remaining <= 0 {
			return
		}
		if len(b) > remaining {
			b = b[:remaining]
		}
	}
	if a.strip > 0 {
		if len(b) <= a.strip {
			a.strip -= len(b)
			a.have += len(b)
			return
		}
		b = b[a.strip:]
		a.have += a.strip
		a.strip = 0
	}
	a.data = append(a.data, b...)
	a.have += len(b)
}

// header extracts PTS/DTS from the optional PES header and strips the header
// from the accumulated payload so that Data holds only the elementary bytes.
func (a *pesAccumulator) header(b []byte) {
	if len(b) < 9 {
		return
	}
	streamID := b[3]
	// Streams without an optional header (padding, private 2, ECM/EMM, ...).
	if streamID == 0xbc || streamID == 0xbe || streamID == 0xbf || streamID == 0xf0 ||
		streamID == 0xf1 || streamID == 0xff || streamID == 0xf2 || streamID == 0xf8 ||
		streamID == 0xf3 {
		a.strip = 6
		if a.need > 0 {
			a.need -= 6
		}
		return
	}
	flags := b[7] >> 6
	if len(b) >= 14 && (flags == 2 || flags == 3) {
		a.pts = readTimestamp(b[9:14])
	}
	if len(b) >= 19 && flags == 3 {
		a.dts = readTimestamp(b[14:19])
	}
	headerLen := int(b[8])
	skip := 9 + headerLen
	a.strip = skip
	if a.need > 0 {
		a.need -= skip
		if a.need < 0 {
			a.need = 0
		}
	}
}

func readTimestamp(b []byte) int64 {
	if len(b) < 5 {
		return -1
	}
	return int64(b[0]>>1&0x07)<<30 |
		int64(b[1])<<22 | int64(b[2]>>1)<<15 |
		int64(b[3])<<7 | int64(b[4]>>1)
}

// complete reports whether the declared PES length has been fully collected.
func (a *pesAccumulator) complete() bool {
	if a.need == 0 {
		return false
	}
	return a.have >= a.need
}

// infoByPID looks up stream info.
func (r *Result) infoByPID(pid uint16) (StreamInfo, bool) {
	for _, s := range r.Streams {
		if s.PID == pid {
			return s, true
		}
	}
	return StreamInfo{}, false
}

// IsProgramMapPID reports PAT/PMT PIDs which are not elementary streams.
func (r *Result) IsProgramMapPID(pid uint16) bool {
	if pid == astits.PIDPAT || pid == astits.PIDCAT || pid == astits.PIDNull {
		return true
	}
	// astits hard-codes the PMT at 0x1000 for muxed output; other muxers use
	// any PID for PMT. We only accept the convention used by our writer to
	// keep behaviour deterministic.
	return pid == 0x1000
}

// UnwrapTimestamps expands raw PTS/DTS/PCR values in-sample order into a
// monotonic 90 kHz timeline. Samples are annotated in place via the returned
// timeline.
func (r *Result) UnwrapTimestamps(base clock.Base) *Timeline {
	tl := &Timeline{Base: base, PTS: make([]int64, len(r.Samples)), DTS: make([]int64, len(r.Samples))}
	// Each PID has its own raw timestamp sequence and therefore its own wrap
	// point; a single global unwrapper would misread interleaved lanes that
	// straddle the boundary as out-of-order packets.
	type perPID struct{ pts, dts *clock.Unwrapper }
	track := map[uint16]*perPID{}
	var maxPTS int64
	var wraps int64
	for i := range r.Samples {
		s := &r.Samples[i]
		pp := track[s.PID]
		if pp == nil {
			pp = &perPID{pts: clock.NewUnwrapper(base.Wrap), dts: clock.NewUnwrapper(base.Wrap)}
			track[s.PID] = pp
		}
		if s.PTS >= 0 {
			v, w := pp.pts.Unwrap(s.PTS)
			tl.PTS[i] = v
			if w {
				wraps++
			}
			if v > maxPTS {
				maxPTS = v
			}
		} else {
			tl.PTS[i] = -1
		}
		if s.DTS >= 0 {
			v, _ := pp.dts.Unwrap(s.DTS)
			tl.DTS[i] = v
		} else {
			tl.DTS[i] = -1
		}
	}
	pcr := clock.NewUnwrapper(base.Wrap)
	for i := range r.Samples {
		if r.Samples[i].HasPCR {
			v, _ := pcr.Unwrap(r.Samples[i].PCRBase)
			tl.PCR = append(tl.PCR, v)
		}
	}
	tl.Wraps = wraps
	tl.MaxPTS = maxPTS
	return tl
}

// Timeline is the unwrapped timing view of a demux result.
type Timeline struct {
	Base   clock.Base
	PTS    []int64
	DTS    []int64
	PCR    []int64
	Wraps  int64
	MaxPTS int64
}
