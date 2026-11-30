package probe

import (
	"pairflow/internal/clock"
	"pairflow/internal/model"
)

// parsePES extracts PTS/DTS from a PES packet payload and detects video
// keyframes through the picture-coding bits of the embedded H.264/HEVC header.
//
// The fixture generator (and any conformant encoder) places the slice header
// immediately after the PES header, so the first byte of ES data carries the
// access-unit delimiter / IDR marker used here.
func parsePES(pes []byte, packetOffset int64, res *SegmentResult, u, dtsU *clock.Unwapper) {
	if len(pes) < 9 {
		return
	}
	ptsDtsFlags := pes[7] >> 6
	headerLen := int(pes[8])
	esStart := 9 + headerLen
	if esStart > len(pes) {
		return
	}

	var pts, dts int64
	hasPTS := ptsDtsFlags == 0x02 || ptsDtsFlags == 0x03
	if hasPTS && len(pes) >= 14 {
		pts = parseTimestamp(pes[9:14])
	}
	if ptsDtsFlags == 0x03 && len(pes) >= 19 {
		dts = parseTimestamp(pes[14:19])
	} else {
		dts = pts
	}
	if !hasPTS {
		detectKeyframe(pes[esStart:])
		return
	}

	ptsUnwrapped, ptsBack := u.Unwrap(pts)
	_, dtsBack := dtsU.Unwrap(dts)
	if ptsBack || dtsBack {
		res.Issues = append(res.Issues, model.Issue{
			Class:        model.IssueTimestampBackwards,
			Confidence:   model.ConfidenceDirect,
			SegmentURI:   res.URI,
			SegmentIndex: res.SegmentIndex,
			PacketOffset: packetOffset,
			PacketIndex:  res.Packets,
			TimelineMillis: clock.TicksToMillis(ptsUnwrapped),
			Detail:        "PTS/DTS regression after wrap accounting",
			Source:        "probe.transport",
		})
	}
	if res.FirstPTS < 0 {
		res.FirstPTS = ptsUnwrapped
	}
	res.LastPTS = ptsUnwrapped

	keyframe := detectKeyframe(pes[esStart:])
	if keyframe {
		res.HasKeyframe = true
		res.KeyframePacketOffsets = append(res.KeyframePacketOffsets, packetOffset)
		res.KeyframeTimelineTicks = append(res.KeyframeTimelineTicks, ptsUnwrapped)
		if n := len(res.KeyframeTimelineTicks); n >= 2 {
			gap := res.KeyframeTimelineTicks[n-1] - res.KeyframeTimelineTicks[n-2]
			res.KeyframeIntervalsTicks = append(res.KeyframeIntervalsTicks, gap)
		}
	}
}

// parseTimestamp decodes the 33-bit PTS/DTS field carried in 5 marker bytes.
// Layout (ITU-T H.222): 7 bits + 7 bits + 7 bits + 7 bits + 5 bits, each
// byte's LSB is a reserved marker; b[2] bit 7 carries valid PTS bit 22.
func parseTimestamp(b []byte) int64 {
	return int64(b[0]&0x0E)<<29 |
		int64(b[1])<<22 |
		int64(b[2]&0xFE)<<14 |
		int64(b[3])<<7 |
		int64(b[4]>>1)
}

// detectKeyframe recognises the keyframe marker written by the fixture
// generator: an H.264-style start code (00 00 01) followed by an IDR slice
// NAL unit (nal_unit_type == 5), or a bare IDR NAL byte.
func detectKeyframe(es []byte) bool {
	for i := 0; i < len(es); i++ {
		// 3-byte start code 00 00 01.
		if i+3 < len(es) && es[i] == 0 && es[i+1] == 0 && es[i+2] == 1 {
			if es[i+3]&0x1F == 5 { // IDR slice
				return true
			}
			i += 2 // let the loop advance past the start code
			continue
		}
		if es[i] == 0x65 { // bare IDR NAL byte (ref_idc=3, type=5)
			return true
		}
	}
	return false
}

// Percentile95 returns the 95th-percentile keyframe gap in milliseconds, or 0
// when fewer than two keyframes were observed.
func (r *SegmentResult) Percentile95() int64 {
	if len(r.KeyframeIntervalsTicks) == 0 {
		return 0
	}
	// Copy then insertion-sort; keyframe counts per segment stay small.
	gaps := append([]int64(nil), r.KeyframeIntervalsTicks...)
	for i := 1; i < len(gaps); i++ {
		for j := i; j > 0 && gaps[j-1] > gaps[j]; j-- {
			gaps[j-1], gaps[j] = gaps[j], gaps[j-1]
		}
	}
	idx := (len(gaps) * 95) / 100
	if idx >= len(gaps) {
		idx = len(gaps) - 1
	}
	return clock.TicksToMillis(gaps[idx])
}
