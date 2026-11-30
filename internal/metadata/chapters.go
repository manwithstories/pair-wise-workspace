package metadata

import (
	"encoding/binary"
	"io"

	"mediascan/internal/clock"
	"mediascan/internal/fault"
	"mediascan/internal/scan"
)

// chpl layout used by mediascan (a compact profile of Nero's chapter list):
//
//	[0..3]  version and flags (FullBox header, version 1)
//	[4]     chapter count (uint8)
//	then for each chapter: start (uint64, 100 ns units), title length
//	(uint8), title bytes.
//
// Starts are converted to the timeline's microseconds with integer
// arithmetic; 100 ns ticks are exact and lossless for microsecond output.
func decodeChapterAt(r io.ReadSeeker, b scan.Box) ([]Event, []fault.Fault) {
	if _, err := r.Seek(int64(b.PayloadOffset()), io.SeekStart); err != nil {
		return nil, []fault.Fault{fault.Wrap(fault.KindMetadata, err, "chpl seek").
			At(0, "", fault.ByteRange{Start: b.Offset, End: b.End()}).AsError()}
	}
	payload := make([]byte, b.Size-b.HeaderSize)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, []fault.Fault{fault.Wrap(fault.KindTruncated, err, "chpl truncated").
			At(0, "", fault.ByteRange{Start: b.Offset, End: b.End()}).AsError()}
	}
	if len(payload) < 5 {
		return nil, []fault.Fault{fault.New(fault.KindMetadata, "chpl payload too short").
			At(0, "", fault.ByteRange{Start: b.Offset, End: b.End()}).AsError()}
	}
	pos := 4
	count := int(payload[pos])
	pos++
	var events []Event
	var fs []fault.Fault
	rate, _ := clock.NewRate(10_000_000) // 100 ns ticks per second
	tl, _ := clock.NewTimeline(rate)
	for i := 0; i < count; i++ {
		if pos+9 > len(payload) {
			fs = append(fs, fault.New(fault.KindTruncated, "chpl entry truncated").
				At(0, "", fault.ByteRange{Start: b.Offset, End: b.End()}).AsError())
			break
		}
		start := binary.BigEndian.Uint64(payload[pos:])
		pos += 8
		n := int(payload[pos])
		pos++
		if pos+n > len(payload) {
			fs = append(fs, fault.New(fault.KindTruncated, "chpl title truncated").
				At(0, "", fault.ByteRange{Start: b.Offset, End: b.End()}).AsError())
			break
		}
		title := string(payload[pos : pos+n])
		pos += n
		point, err := tl.At(clock.Duration{}.WithTicks(int64(start), rate))
		if err != nil {
			fs = append(fs, fault.Wrap(fault.KindOverflow, err, "chapter start").
				At(0, "", fault.ByteRange{Start: b.Offset, End: b.End()}).AsError())
			continue
		}
		events = append(events, Event{
			Kind: KindChapter, Scheme: "chpl", Value: title,
			Rate: int64(rate), Point: point, ByteStart: b.Offset, ByteEnd: b.End(),
		})
	}
	return events, fs
}

// Chapter is one chapter entry, with its start in 100-nanosecond units.
type Chapter struct {
	Start100ns uint64
	Title      string
}
