// Package probe inspects MPEG-TS segment bytes: packet structure, continuity
// counters, PTS/DTS on the shared 90 kHz axis and keyframe placement.
package probe

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"strconv"

	"pairflow/internal/clock"
	"pairflow/internal/model"
)

func itoa(n int) string { return strconv.Itoa(n) }

// TsPacketSize is the fixed MPEG-TS packet length.
const TsPacketSize = 188

// SyncByte marks the start of every TS packet.
const SyncByte byte = 0x47

const (
	pidPAT = 0x0000
	// MaxPayloadPerPacket bounds adaptation+payload parsing work.
)

// SegmentResult holds everything the scanner learned about one segment.
type SegmentResult struct {
	SegmentIndex int
	URI          string
	// Packets is the number of TS packets seen, including truncated ones.
	Packets int
	// FirstPTS / LastPTS live on the unwrapped, segment-local axis.
	FirstPTS int64
	LastPTS  int64
	// KeyframePacketOffsets are byte offsets of packets carrying keyframes.
	KeyframePacketOffsets []int64
	// KeyframeTimelineTicks are the PTS ticks at each keyframe.
	KeyframeTimelineTicks []int64
	// KeyframeIntervalsTicks are gaps between successive keyframes.
	KeyframeIntervalsTicks []int64
	// Issues are direct-evidence findings within this segment.
	Issues []model.Issue
	// HasKeyframe reports at least one random-access sample.
	HasKeyframe bool
	// Truncated is true when the final byte run is shorter than 188 bytes.
	Truncated bool
	// MeasuredDurationTicks is LastPTS-FirstPTS on the unwrapped axis.
	MeasuredDurationTicks int64
}

// continuityState tracks per-PID continuity counters across a segment.
type continuityState struct {
	lastCounter byte
	hasLast     bool
}

// ScanFile opens path and runs the TS packet scanner over it.
func ScanFile(path string, segIndex int, uri string) (*SegmentResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ScanReader(f, segIndex, uri)
}

// ScanReader scans a full segment from r. The reader must deliver exactly the
// segment bytes; a trailing partial packet is reported as truncation.
func ScanReader(r io.Reader, segIndex int, uri string) (*SegmentResult, error) {
	res := &SegmentResult{SegmentIndex: segIndex, URI: uri, FirstPTS: -1}
	buf := make([]byte, TsPacketSize)
	unwapper := clock.NewUnwapper()
	dtsUnwapper := clock.NewUnwapper()
	cc := map[uint16]*continuityState{}
	var offset int64

	for {
		n, err := io.ReadFull(r, buf)
		if errors.Is(err, io.EOF) {
			break
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			if n > 0 {
				res.Truncated = true
				res.Issues = append(res.Issues, model.Issue{
					Class:        model.IssueTruncatedPacket,
					Confidence:   model.ConfidenceDirect,
					SegmentURI:   uri,
					SegmentIndex: segIndex,
					PacketOffset: offset,
					PacketIndex:  res.Packets,
					Detail:       "trailing partial packet of " + itoa(n) + " bytes",
					Source:       "probe.transport",
				})
			}
			break
		}
		if err != nil {
			return nil, err
		}
		scanPacket(buf, offset, res, unwapper, dtsUnwapper, cc)
		offset += TsPacketSize
		res.Packets++
	}

	if res.FirstPTS >= 0 {
		res.MeasuredDurationTicks = res.LastPTS - res.FirstPTS
	}
	if !res.HasKeyframe && res.Packets > 0 {
		res.Issues = append(res.Issues, model.Issue{
			Class:        model.IssueNoKeyframe,
			Confidence:   model.ConfidenceDirect,
			SegmentURI:   uri,
			SegmentIndex: segIndex,
			PacketOffset: -1,
			PacketIndex:  -1,
			Detail:       "segment contains no keyframe",
			Source:       "probe.keyframes",
		})
	}
	return res, nil
}

func scanPacket(pkt []byte, offset int64, res *SegmentResult, u, dtsU *clock.Unwapper, cc map[uint16]*continuityState) {
	segIndex := res.SegmentIndex
	uri := res.URI
	if pkt[0] != SyncByte {
		res.Issues = append(res.Issues, model.Issue{
			Class:        model.IssueBadSync,
			Confidence:   model.ConfidenceDirect,
			SegmentURI:   uri,
			SegmentIndex: segIndex,
			PacketOffset: offset,
			PacketIndex:  res.Packets,
			Detail:       "missing 0x47 sync byte",
			Source:       "probe.transport",
		})
		return
	}
	pid := binary.BigEndian.Uint16(pkt[1:3]) & 0x1FFF
	payloadUnitStart := pkt[1]&0x40 != 0
	adaptation := pkt[3] >> 4
	ccVal := pkt[3] & 0x0F
	hasPayload := adaptation&0x01 != 0

	// Continuity accounting skips adaptation-only packets (no payload). The
	// 4-bit counter naturally wraps from 15 to 0, so the only legal successor
	// is (last+1)&0x0F; anything else is a discontinuity (duplicate/gap).
	if pid != pidPAT && adaptation != 0x02 {
		state := cc[pid]
		if state == nil {
			state = &continuityState{}
			cc[pid] = state
		}
		if state.hasLast && ccVal != (state.lastCounter+1)&0x0F {
			res.Issues = append(res.Issues, model.Issue{
				Class:        model.IssueContinuity,
				Confidence:   model.ConfidenceDirect,
				SegmentURI:   uri,
				SegmentIndex: segIndex,
				PacketOffset: offset,
				PacketIndex:  res.Packets,
				Detail:       "continuity counter discontinuity on PID",
				Source:       "probe.transport",
			})
		}
		state.lastCounter = ccVal
		state.hasLast = true
	}

	payloadStart, payloadEnd := 4, TsPacketSize
	if adaptation&0x02 != 0 { // adaptation field present
		al := int(pkt[4])
		payloadStart = 5 + al
		if payloadStart > TsPacketSize {
			res.Issues = append(res.Issues, model.Issue{
				Class:        model.IssueTruncatedPacket,
				Confidence:   model.ConfidenceDirect,
				SegmentURI:   uri,
				SegmentIndex: segIndex,
				PacketOffset: offset,
				PacketIndex:  res.Packets,
				Detail:       "adaptation field exceeds packet",
				Source:       "probe.transport",
			})
			return
		}
	}
	if !hasPayload || payloadStart >= payloadEnd {
		return
	}

	// PES packets begin at payload-unit-start on elementary stream PIDs.
	if payloadUnitStart && payloadEnd-payloadStart >= 4 &&
		pkt[payloadStart] == 0 && pkt[payloadStart+1] == 0 && pkt[payloadStart+2] == 1 {
		parsePES(pkt[payloadStart:payloadEnd], offset, res, u, dtsU)
	}
}
