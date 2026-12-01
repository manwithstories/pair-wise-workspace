// Package probe streams media packets, cross-checks them against the
// container index and produces the packet ranges and timeline mappings that
// downstream edit/audio stages consume. All defects are classified into
// truncated/corrupt/index-gap/illegal-timestamp with a byte offset and the
// last confirmable timestamp, accurate to within one packet.
package probe

import (
	"mediad/internal/clock"
	"mediad/internal/fault"
	"mediad/internal/manifest"
	"mediad/internal/mpx"
)

// PacketRange bounds one stream's usable packet region.
type PacketRange struct {
	Stream       uint8
	FirstOrdinal int64
	LastOrdinal  int64
	FirstPts     int64
	LastGoodPts  int64
	PacketCount  int64
}

// StreamReport is the probe verdict for one stream.
type StreamReport struct {
	MPXIndex     int
	MediaType    uint8
	Channels     int
	SampleRate   int
	Timebase     clock.Rational
	StartPts     int64
	Range        PacketRange
	Present      bool
	MissingAudio bool
}

// DamageReport is the terminal summary consumed by the CLI.
type DamageReport struct {
	Kind        string `json:"kind"`
	OffsetBytes int64  `json:"damage_offset_bytes"`
	TimeMS      int64  `json:"damage_time_ms"`
	PacketOrd   int64  `json:"packet_ordinal"`
	Stream      int    `json:"stream_index"`
}

// Report is the full probe output.
type Report struct {
	Path        string
	Header      *mpx.Header
	Packets     []mpx.Packet
	Streams     []StreamReport
	Damages     []DamageReport
	Truncated   bool
	LastGoodPts map[int]int64
	// LocateErrorPackets is the maximum distance, in packets, between any
	// detected defect anchor and the nearest real packet boundary.
	LocateErrorPackets int
}

// Scan opens one manifest source and scans it end to end.
func Scan(src *manifest.Source, absPath string) (*Report, error) {
	h, err := mpx.ReadHeader(absPath)
	if err != nil {
		return nil, fault.New(fault.KindCorruptPacket, fault.PhaseProbe,
			"cannot read container header: "+err.Error()).WithOffset(0)
	}
	res, err := mpx.ScanFile(absPath, h)
	if err != nil {
		return nil, err
	}
	rep := &Report{
		Path:        absPath,
		Header:      h,
		Packets:     res.Packets,
		Truncated:   res.Truncated,
		LastGoodPts: map[int]int64{},
	}
	rep.buildStreamReports(src, h, res)
	rep.classifyDamages(h, res)
	rep.computeLocateError(res)
	return rep, nil
}

func (r *Report) buildStreamReports(src *manifest.Source, h *mpx.Header, res *mpx.ScanResult) {
	for i, desc := range h.Streams {
		tb, _ := clock.New(int64(desc.TimebaseNum), int64(desc.TimebaseDen))
		sr := StreamReport{
			MPXIndex: i, MediaType: desc.Type, Channels: int(desc.Channels),
			SampleRate: int(desc.SampleRate), Timebase: tb,
			StartPts: int64(desc.StartPts), Present: false,
		}
		var first, last int64 = -1, -1
		var firstPts, lastPts int64
		var count int64
		for _, p := range res.Packets {
			if int(p.Stream) != i {
				continue
			}
			sr.Present = true
			if first < 0 {
				first, firstPts = p.Ordinal, int64(p.Pts)
			}
			last, lastPts = p.Ordinal, int64(p.Pts)
			count++
		}
		sr.Range = PacketRange{
			Stream: uint8(i), FirstOrdinal: first, LastOrdinal: last,
			FirstPts: firstPts, LastGoodPts: lastPts, PacketCount: count,
		}
		r.LastGoodPts[i] = lastPts
		// A source that declares an audio binding but has no audio stream
		// is a missing-audio condition, handled explicitly downstream.
		if desc.Type == mpx.StreamVideo {
			if binding := srcAudioBinding(src, i); binding != nil && !hasAudioStream(h) {
				sr.MissingAudio = true
			}
		}
		r.Streams = append(r.Streams, sr)
	}
}

func srcAudioBinding(src *manifest.Source, mpxIndex int) *manifest.StreamBinding {
	for i := range src.Streams {
		b := &src.Streams[i]
		if b.MPXIndex == mpxIndex && b.Role == "audio" {
			return b
		}
	}
	return nil
}

func hasAudioStream(h *mpx.Header) bool {
	for _, s := range h.Streams {
		if s.Type == mpx.StreamAudio {
			return true
		}
	}
	return false
}

// MissingAudioBinding reports whether an optional audio binding has no
// backing audio stream anywhere in the container.
func (r *Report) MissingAudioBinding(b manifest.StreamBinding) bool {
	if b.Role != "audio" {
		return false
	}
	for _, s := range r.Streams {
		if s.MPXIndex == b.MPXIndex && s.MediaType == mpx.StreamAudio && s.Present {
			return false
		}
	}
	return true
}
