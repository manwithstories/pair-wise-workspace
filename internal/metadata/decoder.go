// Package metadata extracts timed metadata (WebVTT cues, chapter marks and
// the agreed ID3/emsg/SEI encapsulation) from segment files.
//
// Everything is expressed in the shared 90 kHz clock. Raw source offsets are
// preserved: every TimedEvent keeps both its byte offset inside the segment
// and its original pre-unwrap PTS, so a timestamp reset can be traced from
// parsing through alignment without losing the raw observation.
package metadata

import (
	"errors"
	"fmt"
	"os"

	"metaaudit/internal/fault"
	"metaaudit/internal/segfile"
	"metaaudit/internal/timebase"
)

// Kind enumerates the timed metadata track types.
type Kind string

const (
	KindVTT     Kind = "webvtt"
	KindChapter Kind = "chapter"
	KindID3     Kind = "id3"
	KindEMSG    Kind = "emsg"
	KindSEI     Kind = "sei"
)

// frameKind maps container frame tags to metadata kinds.
var frameKind = map[string]Kind{
	segfile.TagVTT:  KindVTT,
	segfile.TagCHAP: KindChapter,
	segfile.TagID3:  KindID3,
	segfile.TagEMSG: KindEMSG,
	segfile.TagSEI:  KindSEI,
}

// TimedEvent is one extracted metadata observation.
type TimedEvent struct {
	Kind Kind
	// PTS is the unwrapped, shared-clock timestamp in 90 kHz ticks.
	PTS int64
	// RawPTS is the timestamp as carried on the wire (pre-unwrap).
	RawPTS int64
	// ByteOffset locates the frame header inside the segment file.
	ByteOffset int64
	Text       string
}

// SegmentResult is the full decode outcome for one segment.
type SegmentResult struct {
	Variant string
	Seq     int64
	Path    string
	Events  []TimedEvent
	// Status is "ok", "quarantined" or "skipped".
	Status string
	// Reason explains quarantine/skip decisions for the per-segment report.
	Reason string
	// FirstPTS/LastPTS bracket the segment on the shared clock.
	FirstPTS int64
	LastPTS  int64
	// DurationTicks is the nominal EXTINF duration in shared ticks,
	// filled in by the fan-out worker from the source index.
	DurationTicks int64
}

// ptsMod33 is the MPEG 33-bit timestamp modulus (2^33).
const ptsMod33 int64 = 1 << 33

// Decoder turns segment files into timed events while recording every
// truncation, CRC, wrap, duplicate and reset into the shared fault log.
type Decoder struct {
	clock timebase.Clock
	log   *fault.Log
	// prev holds the last unwrapped PTS per variant, for monotonic checks.
	prev map[string]int64
}

// NewDecoder builds a Decoder on the given source clock rate.
func NewDecoder(rate int64, log *fault.Log) (*Decoder, error) {
	c, err := timebase.New(rate)
	if err != nil {
		return nil, err
	}
	return &Decoder{clock: c, log: log, prev: map[string]int64{}}, nil
}

// DecodeSegment reads and parses one segment. Missing segments are skipped
// with an explanation; corrupted ones are quarantined but still yield any
// readable events so downstream reporting stays complete.
func (d *Decoder) DecodeSegment(variant string, seq int64, path string, missing bool) SegmentResult {
	res := SegmentResult{Variant: variant, Seq: seq, Path: path, FirstPTS: -1, LastPTS: -1}
	if missing {
		res.Status, res.Reason = "skipped", "index gap: segment page missing, not silently filled"
		return res
	}
	data, err := os.ReadFile(path)
	if err != nil {
		res.Status, res.Reason = "skipped", fmt.Sprintf("unreadable: %v", err)
		d.log.Add(fault.Record{
			Code: fault.CodeIndexGap, Severity: fault.SeverityRecovered,
			Variant: variant, Seq: seq, ByteOffset: -1, Ticks: -1,
			Stage: "metadata", Msg: res.Reason,
		})
		return res
	}
	frames, derr := segfile.Decode(data)
	res = d.ingestFrames(res, frames)

	var trunc *segfile.TruncationError
	var crc *segfile.CRCError
	switch {
	case errors.As(derr, &trunc):
		res.Status = "quarantined"
		res.Reason = fmt.Sprintf("truncated tail at byte %d", trunc.Offset)
		d.log.Add(fault.Record{
			Code: fault.CodeTruncated, Severity: fault.SeverityQuarantined,
			Variant: variant, Seq: seq, ByteOffset: trunc.Offset, Ticks: res.LastPTS,
			Stage: "metadata", Msg: "segment ends in the middle of a frame",
		})
	case errors.As(derr, &crc):
		res.Status = "quarantined"
		res.Reason = fmt.Sprintf("crc mismatch, first bad byte at %d", crc.Offset)
		d.log.Add(fault.Record{
			Code: fault.CodeCRC, Severity: fault.SeverityQuarantined,
			Variant: variant, Seq: seq, ByteOffset: crc.Offset, Ticks: res.LastPTS,
			Stage: "metadata", Msg: "frame payload failed checksum verification",
		})
	case derr != nil:
		res.Status, res.Reason = "skipped", derr.Error()
	}
	if res.Status == "" {
		res.Status = "ok"
	}
	return res
}

// ingestFrames converts raw frames to shared-clock events, applying 33-bit
// unwrap and monotonicity checks.
func (d *Decoder) ingestFrames(res SegmentResult, frames []segfile.Frame) SegmentResult {
	prev := d.prev[res.Variant]
	havePrev := false
	if _, ok := d.prev[res.Variant]; ok {
		havePrev = true
	}
	for _, f := range frames {
		shared := d.clock.ToShared(f.PTS)
		raw := shared
		pts, wrapped := unwrap(shared, prev, havePrev)
		if wrapped {
			d.log.Add(fault.Record{
				Code: fault.CodePTSWrap, Severity: fault.SeverityRecovered,
				Variant: res.Variant, Seq: res.Seq, ByteOffset: f.Offset, Ticks: pts,
				Stage: "metadata",
				Msg:   fmt.Sprintf("33-bit rollover from %d to %d unwrapped", prev, raw),
			})
		}
		if havePrev && pts < prev {
			d.log.Add(fault.Record{
				Code: fault.CodePTSReset, Severity: fault.SeverityQuarantined,
				Variant: res.Variant, Seq: res.Seq, ByteOffset: f.Offset, Ticks: pts,
				Stage: "metadata",
				Msg:   fmt.Sprintf("timestamp moved backwards: %d -> %d", prev, pts),
			})
		} else if havePrev && pts == prev {
			d.log.Add(fault.Record{
				Code: fault.CodeDuplicatePTS, Severity: fault.SeverityRecovered,
				Variant: res.Variant, Seq: res.Seq, ByteOffset: f.Offset, Ticks: pts,
				Stage: "metadata", Msg: "duplicate timestamp on adjacent frames",
			})
		}
		if k, ok := frameKind[f.Tag]; ok {
			res.Events = append(res.Events, TimedEvent{
				Kind: k, PTS: pts, RawPTS: raw,
				ByteOffset: f.Offset, Text: string(f.Payload),
			})
		}
		if res.FirstPTS < 0 {
			res.FirstPTS = pts
		}
		res.LastPTS = pts
		if !havePrev || pts > prev {
			prev, havePrev = pts, true
		}
	}
	d.prev[res.Variant] = prev
	return res
}

// unwrap lifts a 33-bit value onto a monotonic timeline. A backwards jump
// larger than half the modulus is treated as a rollover.
func unwrap(raw, prev int64, havePrev bool) (pts int64, wrapped bool) {
	if !havePrev {
		return raw, false
	}
	pts = raw
	for pts < prev-ptsMod33/2 {
		pts += ptsMod33
		wrapped = true
	}
	return pts, wrapped
}
