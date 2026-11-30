// Package metadata decodes cross-track timed events: emsg boxes, H.264 SEI
// user data, subtitle samples and chapter markers, and normalises each onto
// an exact rational timeline.
package metadata

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/abema/go-mp4"

	"mediascan/internal/clock"
	"mediascan/internal/fault"
	"mediascan/internal/scan"
)

// Kind labels a timed event's origin.
type Kind string

const (
	KindEmsg     Kind = "emsg"
	KindSEI      Kind = "sei"
	KindSubtitle Kind = "subtitle"
	KindChapter  Kind = "chapter"
	KindID3      Kind = "id3"
)

// Event is one metadata item placed on the timeline.
type Event struct {
	Kind     Kind
	TrackID  uint32
	Scheme   string // emsg scheme_id_uri or SEI UUID label
	Value    string
	Duration int64 // ticks; 0 when unknown
	Rate     int64 // event timescale; 0 when it inherits the track rate
	// Point is the resolved absolute position. For events whose own
	// timescale differs from the track, Point.Rate holds the event rate.
	Point     clock.Point
	ByteStart uint64
	ByteEnd   uint64
	Payload   []byte
}

// Timeline bundles a track's resolved events in presentation order.
type Timeline struct {
	TrackID uint32
	Handler string
	Events  []Event
	Faults  []fault.Fault
}

// Result is the decode output for a whole file.
type Result struct {
	Timelines []Timeline
	Faults    *fault.List
	// Events is every decoded event flattened and sorted by absolute time.
	Events []Event
}

// Decode extracts metadata from the scan result. emsg boxes are top-level;
// SEI, ID3 and subtitle payloads are read from the indexed sample ranges.
// r must be at least seekable over the input whose sample offsets were
// recorded by scan.
func Decode(r io.ReadSeeker, sc *scan.ScanResult, tracks []scan.Track) (*Result, error) {
	res := &Result{Faults: &fault.List{}}
	var all []Event

	for _, b := range sc.Boxes {
		if b.Type != "emsg" {
			continue
		}
		ev, fs := decodeEmsgAt(r, b)
		res.Faults.Extend(fs)
		if ev != nil {
			all = append(all, *ev)
		}
	}

	for _, tr := range tracks {
		tl, fs := decodeTrackMetadata(r, tr)
		res.Faults.Extend(fs)
		res.Timelines = append(res.Timelines, tl)
		all = append(all, tl.Events...)
	}

	// Chapters live in udta/chpl, which the scanner records but does not
	// descend into; decode them from the box coordinates directly.
	for _, b := range sc.Boxes {
		if b.Type != "chpl" {
			continue
		}
		evs, fs := decodeChapterAt(r, b)
		res.Faults.Extend(fs)
		all = append(all, evs...)
	}

	sortEvents(all)
	res.Events = all
	return res, nil
}

func decodeEmsgAt(r io.ReadSeeker, b scan.Box) (*Event, []fault.Fault) {
	var fs []fault.Fault
	if _, err := r.Seek(int64(b.PayloadOffset()), io.SeekStart); err != nil {
		return nil, []fault.Fault{fault.Wrap(fault.KindMetadata, err, "emsg seek").
			At(0, "", fault.ByteRange{Start: b.Offset, End: b.End()}).AsError()}
	}
	box, _, err := mp4.UnmarshalAny(r, mp4.BoxTypeEmsg(), b.Size-b.HeaderSize, mp4.Context{})
	if err != nil {
		return nil, []fault.Fault{fault.Wrap(fault.KindMetadata, err, "emsg undecodable").
			At(0, "", fault.ByteRange{Start: b.Offset, End: b.End()}).AsError()}
	}
	emsg := box.(*mp4.Emsg)
	if emsg.Timescale == 0 {
		return nil, []fault.Fault{fault.New(fault.KindTimebase, "emsg timescale is zero").
			At(0, "", fault.ByteRange{Start: b.Offset, End: b.End()}).AsError()}
	}
	rate, err := clock.NewRate(int64(emsg.Timescale))
	if err != nil {
		return nil, []fault.Fault{fault.Wrap(fault.KindTimebase, err, "emsg timescale").
			At(0, "", fault.ByteRange{Start: b.Offset, End: b.End()}).AsError()}
	}
	var ticks int64
	if emsg.GetVersion() == 0 {
		ticks = int64(emsg.PresentationTimeDelta)
	} else {
		ticks = int64(emsg.PresentationTime)
	}
	if ticks < 0 {
		fs = append(fs, fault.New(fault.KindNegativeTime, "emsg presentation time is negative").
			At(0, "", fault.ByteRange{Start: b.Offset, End: b.End()}).AsError())
	}
	tl, _ := clock.NewTimeline(rate)
	point, perr := tl.At(clock.Duration{}.WithTicks(ticks, rate))
	if perr != nil {
		return nil, []fault.Fault{fault.Wrap(fault.KindOverflow, perr, "emsg presentation time").
			At(0, "", fault.ByteRange{Start: b.Offset, End: b.End()}).AsError()}
	}
	ev := &Event{
		Kind:      KindEmsg,
		Scheme:    emsg.SchemeIdUri,
		Value:     emsg.Value,
		Duration:  int64(emsg.EventDuration),
		Rate:      int64(emsg.Timescale),
		Point:     point,
		ByteStart: b.Offset,
		ByteEnd:   b.End(),
		Payload:   emsg.MessageData,
	}
	return ev, fs
}

// decodeTrackMetadata walks a track's samples, pulling SEI NAL units from
// video samples, ID3 tags from metadata samples and subtitle text from text
// samples. Every event is anchored with the sample's exact DTS.
func decodeTrackMetadata(r io.ReadSeeker, tr scan.Track) (Timeline, []fault.Fault) {
	var fs []fault.Fault
	tl := Timeline{TrackID: tr.ID, Handler: tr.Handler}
	if tr.Timescale == 0 {
		fs = append(fs, fault.New(fault.KindTimebase, "track timescale is zero; metadata dropped").
			At(tr.ID, tr.Handler, fault.ByteRange{Start: tr.Trak.Offset, End: tr.Trak.End()}).AsError())
		return tl, fs
	}
	rate, _ := clock.NewRate(int64(tr.Timescale))
	timeline, _ := clock.NewTimeline(rate)

	for _, s := range tr.Samples {
		switch tr.Handler {
		case "vide":
			evs, f := decodeVideoSEI(r, tr, s, timeline, rate)
			fs = append(fs, f...)
			tl.Events = append(tl.Events, evs...)
		case "meta":
			evs, f := decodeID3(r, tr, s, timeline, rate)
			fs = append(fs, f...)
			tl.Events = append(tl.Events, evs...)
		case "text", "sbtl", "subt":
			evs, f := decodeSubtitle(r, tr, s, timeline, rate)
			fs = append(fs, f...)
			tl.Events = append(tl.Events, evs...)
		}
	}
	sortEvents(tl.Events)
	return tl, fs
}

// decodeVideoSEI extracts SEI NAL units (type 6) from an AVCC-framed
// sample. Samples that are not AVCC or have no SEI yield nothing.
func decodeVideoSEI(r io.ReadSeeker, tr scan.Track, s scan.Sample, tl clock.Timeline, rate clock.Rate) ([]Event, []fault.Fault) {
	body, err := readSample(r, s)
	if err != nil {
		return nil, []fault.Fault{fault.Wrap(fault.KindTruncated, err, "SEI sample unreadable").
			At(tr.ID, tr.Handler, fault.ByteRange{Start: s.Offset, End: s.End()}).AsError()}
	}
	var events []Event
	var fs []fault.Fault
	for _, nal := range splitAVCC(body) {
		if len(nal) == 0 || nal[0]&0x1f != 6 {
			continue
		}
		for _, payload := range seiPayloads(nal[1:]) {
			uuid := seiUUID(payload)
			dur := clock.Duration{}.WithTicks(int64(s.Duration), rate)
			point, err := tl.At(clock.Duration{}.WithTicks(int64(s.DTS), rate))
			if err != nil {
				fs = append(fs, fault.Wrap(fault.KindOverflow, err, "SEI timestamp").
					At(tr.ID, tr.Handler, fault.ByteRange{Start: s.Offset, End: s.End()}).AsError())
				continue
			}
			events = append(events, Event{
				Kind: KindSEI, TrackID: tr.ID, Scheme: uuidLabel(uuid), Value: "sei",
				Duration: dur.Ticks(), Rate: int64(rate),
				Point: point, ByteStart: s.Offset, ByteEnd: s.End(), Payload: payload,
			})
		}
	}
	return events, fs
}

// WithTicks attaches ticks to a rate, producing a Duration. It keeps the
// clock package's construction rules in one place for metadata decoding.
func (e Event) DurationPoint() clock.Duration {
	return clock.Duration{}.WithTicks(e.Duration, clock.MustRate(e.RateOrDefault()))
}

// RateOrDefault returns the event's own rate or a sane default.
func (e Event) RateOrDefault() int64 {
	if e.Rate > 0 {
		return e.Rate
	}
	return 90000
}

func readSample(r io.ReadSeeker, s scan.Sample) ([]byte, error) {
	if _, err := r.Seek(int64(s.Offset), io.SeekStart); err != nil {
		return nil, err
	}
	buf := make([]byte, s.Size)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// splitAVCC splits a length-prefixed NAL stream (4-byte lengths) into NAL
// units. A malformed final length is truncated rather than treated as an
// error so diagnostics still report what was readable.
func splitAVCC(b []byte) [][]byte {
	var out [][]byte
	for len(b) >= 4 {
		n := int(binary.BigEndian.Uint32(b))
		b = b[4:]
		if n <= 0 || n > len(b) {
			break
		}
		out = append(out, b[:n])
		b = b[n:]
	}
	return out
}

// seiPayloads splits an SEI RBSP into payloads, stripping emulation
// prevention bytes. Each returned slice excludes the header and stops at
// the trailing 0x80 byte.
func seiPayloads(b []byte) [][]byte {
	b = stripEmulationPrevention(b)
	var out [][]byte
	for len(b) > 0 && b[0] != 0x80 {
		ptype := int(b[0])
		b = b[1:]
		// payload type may be extended with 0xFF
		for len(b) > 0 && b[0] == 0xFF {
			ptype += 255
			b = b[1:]
		}
		if len(b) == 0 {
			break
		}
		psize := 0
		psize += int(b[0])
		b = b[1:]
		for len(b) > 0 && b[psize-1] == 0xFF && psize > 0 {
			psize += int(b[0])
			b = b[1:]
		}
		if psize > len(b) {
			break
		}
		payload := append([]byte(nil), b[:psize]...)
		b = b[psize:]
		out = append(out, append([]byte{byte(ptype)}, payload...))
	}
	return out
}

func stripEmulationPrevention(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for i, c := range b {
		if i >= 2 && c == 3 && b[i-1] == 0 && b[i-2] == 0 {
			continue
		}
		out = append(out, c)
	}
	return out
}

// seiUUID returns the 16-byte UUID of a user_data_unregistered SEI, or an
// empty slice for other payload types.
func seiUUID(payload []byte) []byte {
	if len(payload) < 17 || payload[0] != 5 {
		return nil
	}
	return payload[1:17]
}

func uuidLabel(u []byte) string {
	if len(u) < 16 {
		return "sei:user_data"
	}
	return fmt.Sprintf("uuid:%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}

// decodeID3 extracts ID3v2 framing/TXXX style tags from metadata samples.
// Only the timestamp frame (PRIV) is turned into a timed event; unknown
// frames are reported once as a metadata fault.
func decodeID3(r io.ReadSeeker, tr scan.Track, s scan.Sample, tl clock.Timeline, rate clock.Rate) ([]Event, []fault.Fault) {
	body, err := readSample(r, s)
	if err != nil {
		return nil, []fault.Fault{fault.Wrap(fault.KindTruncated, err, "ID3 sample unreadable").
			At(tr.ID, tr.Handler, fault.ByteRange{Start: s.Offset, End: s.End()}).AsError()}
	}
	if len(body) < 10 || string(body[:3]) != "ID3" {
		return nil, []fault.Fault{fault.New(fault.KindMetadata, "sample is not an ID3 tag").
			At(tr.ID, tr.Handler, fault.ByteRange{Start: s.Offset, End: s.End()})}
	}
	point, err := tl.At(clock.Duration{}.WithTicks(int64(s.DTS), rate))
	if err != nil {
		return nil, []fault.Fault{fault.Wrap(fault.KindOverflow, err, "ID3 timestamp").
			At(tr.ID, tr.Handler, fault.ByteRange{Start: s.Offset, End: s.End()}).AsError()}
	}
	text := string(bytesTillNUL(body[10:]))
	return []Event{{
		Kind: KindID3, TrackID: tr.ID, Scheme: "id3", Value: text,
		Duration: int64(s.Duration), Rate: int64(rate),
		Point: point, ByteStart: s.Offset, ByteEnd: s.End(), Payload: body,
	}}, nil
}

func bytesTillNUL(b []byte) []byte {
	for i, c := range b {
		if c == 0 {
			return b[:i]
		}
	}
	return b
}

// decodeSubtitle treats a text sample as UTF-8 subtitle text anchored at
// the sample's DTS.
func decodeSubtitle(r io.ReadSeeker, tr scan.Track, s scan.Sample, tl clock.Timeline, rate clock.Rate) ([]Event, []fault.Fault) {
	body, err := readSample(r, s)
	if err != nil {
		return nil, []fault.Fault{fault.Wrap(fault.KindTruncated, err, "subtitle sample unreadable").
			At(tr.ID, tr.Handler, fault.ByteRange{Start: s.Offset, End: s.End()}).AsError()}
	}
	point, err := tl.At(clock.Duration{}.WithTicks(int64(s.DTS), rate))
	if err != nil {
		return nil, []fault.Fault{fault.Wrap(fault.KindOverflow, err, "subtitle timestamp").
			At(tr.ID, tr.Handler, fault.ByteRange{Start: s.Offset, End: s.End()}).AsError()}
	}
	return []Event{{
		Kind: KindSubtitle, TrackID: tr.ID, Scheme: "text", Value: string(bytesTillNUL(body)),
		Duration: int64(s.Duration), Rate: int64(rate),
		Point: point, ByteStart: s.Offset, ByteEnd: s.End(), Payload: body,
	}}, nil
}

func sortEvents(evs []Event) {
	// Stable insertion sort over (micros, track, kind) so equal timestamps
	// keep track order without an extra import in callers.
	for i := 1; i < len(evs); i++ {
		v := evs[i]
		j := i - 1
		for j >= 0 && less(v, evs[j]) {
			evs[j+1] = evs[j]
			j--
		}
		evs[j+1] = v
	}
}

func less(a, b Event) bool {
	if a.Point.Micros != b.Point.Micros {
		return a.Point.Micros < b.Point.Micros
	}
	if a.TrackID != b.TrackID {
		return a.TrackID < b.TrackID
	}
	return a.Kind < b.Kind
}
