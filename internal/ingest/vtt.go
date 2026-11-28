// Package ingest parses archival subtitle and timed-metadata sources into
// timeline events on the shared clock. Parsers are byte-oriented: each finding
// records the first offending byte offset and scans on when it is recoverable.
package ingest

import (
	"bytes"
	"errors"
	"strconv"
	"strings"

	"archivist/internal/clock"
	"archivist/internal/diag"
	"archivist/internal/model"
)

// Track identifiers used by the fixture and by the manifest writer. They are
// stable so index keys remain reproducible across runs.
const (
	TrackSubtitles    = "subs:main"
	TrackSubtitlesSRT = "subs:srt"
	TrackID3          = "meta:id3"
	TrackEmsg         = "meta:emsg"
	TrackSEI          = "meta:sei"
)

// SubtitleParseResult is the output of a VTT or SRT parse.
type SubtitleParseResult struct {
	Events   []model.Event
	Findings []*diag.Error // retained findings, bounded by maxRetainedFindings
	Bad      int           // total recoverable findings, including unretained
	Format   string        // "vtt" or "srt"
	Track    string
}

// First returns the first retained finding, if any.
func (r SubtitleParseResult) First() *diag.Error {
	if len(r.Findings) == 0 {
		return nil
	}
	return r.Findings[0]
}

// maxRetainedFindings bounds per-source diagnostic memory while Bad still
// counts every finding.
const maxRetainedFindings = 256

// attachFile stamps the source path on retained findings.
func (r *SubtitleParseResult) attachFile(file string) {
	for _, f := range r.Findings {
		if f.File == "" {
			f.File = file
		}
	}
}

const (
	maxSubtitleCueBytes = 1 << 20
	maxSubtitleEvents   = 1 << 18
	// maxSubtitleCueTicks bounds one cue at 24 hours on the 90 kHz base.
	maxSubtitleCueTicks = 24 * 3600 * clock.Timescale
)

// ParseWebVTT parses a WebVTT file. Malformed cues are reported as recoverable
// diagnostics and skipped; a truncated final cue that cannot be terminated is
// also recoverable. The parser never guesses at timestamps.
func ParseWebVTT(data []byte, track, file, digest string) SubtitleParseResult {
	res := SubtitleParseResult{Format: "vtt", Track: track}
	if len(data) == 0 {
		res.record(diag.New("vtt.header", diag.KindTruncated, track, 0, clock.Range{}, false, true, nil))
		return res
	}
	lines := splitLines(data)
	// Require the WEBVTT signature to find the header, else treat as malformed
	// from byte 0 but still attempt cue scanning afterwards.
	if len(lines) == 0 || !strings.HasPrefix(lines[0].text, "WEBVTT") {
		if len(lines) == 0 {
			res.record(diag.New("vtt.header", diag.KindTruncated, track, 0, clock.Range{}, false, true, nil))
			return res
		}
		res.record(diag.New("vtt.header", diag.KindCorrupt, track, lines[0].off, clock.Range{}, false, true, nil))
	}
	parseCues(&res, lines, true, track, file, digest)
	res.attachFile(file)
	return res
}

// ParseSRT parses a SubRip file with comma or dot fraction separators. The
// numeric cue index line is optional when a timing line follows.
func ParseSRT(data []byte, track, file, digest string) SubtitleParseResult {
	res := SubtitleParseResult{Format: "srt", Track: track}
	parseCues(&res, splitLines(data), false, track, file, digest)
	res.attachFile(file)
	return res
}

type line struct {
	text string
	off  int64
}

func (r *SubtitleParseResult) record(err *diag.Error) {
	r.Bad++
	if len(r.Findings) < maxRetainedFindings {
		r.Findings = append(r.Findings, err)
	}
}

// splitLines returns non-newline-terminated lines with their byte offsets,
// tolerating CRLF and a final line without newline (flagged via data length).
func splitLines(data []byte) []line {
	var out []line
	start := 0
	for i := 0; i <= len(data); i++ {
		if i == len(data) || data[i] == '\n' {
			text := data[start:i]
			text = bytes.TrimSuffix(text, []byte("\r"))
			out = append(out, line{text: string(text), off: int64(start)})
			start = i + 1
		}
	}
	return out
}

// parseCues walks timing blocks. It is shared by VTT and SRT; the boolean
// controls VTT-only syntax such as cue settings and NOTE/STYLE blocks.
func parseCues(res *SubtitleParseResult, lines []line, vtt bool, track, file, digest string) {
	i := 0
	if vtt {
		// Advance past the signature line, then any header metadata lines up
		// to the blank separator. A file that ends here is truncated.
		i = 1
		for i < len(lines) && strings.TrimSpace(lines[i].text) != "" {
			i++
		}
		if i >= len(lines) {
			res.record(diag.New("vtt.header", diag.KindTruncated, track, int64(len(lines[0].text)), clock.Range{}, false, true, nil))
			return
		}
	}
	for i < len(lines) {
		ln := lines[i]
		trimmed := strings.TrimSpace(ln.text)
		if trimmed == "" {
			i++
			continue
		}
		if vtt {
			switch {
			case strings.HasPrefix(trimmed, "NOTE"):
				i++
				for i < len(lines) && strings.TrimSpace(lines[i].text) != "" {
					i++
				}
				continue
			case strings.HasPrefix(trimmed, "STYLE"), strings.HasPrefix(trimmed, "REGION"):
				i++
				for i < len(lines) && strings.TrimSpace(lines[i].text) != "" {
					i++
				}
				continue
			}
		}
		// Optional cue identifier: a non-timing line advances to the timing.
		if !isTimingLine(trimmed) {
			i++
			if i >= len(lines) {
				res.record(diag.New("vtt.cue", diag.KindTruncated, track, ln.off, clock.Range{}, false, true, nil))
				return
			}
			if !isTimingLine(strings.TrimSpace(lines[i].text)) {
				if i == len(lines)-1 {
					// The file ends mid-body or mid-timing; there is no data
					// after this line, so report a single truncation at it.
					res.record(diag.New("vtt.cue", diag.KindTruncated, track, lines[i].off, clock.Range{}, false, true, nil))
					return
				}
				// Not a valid cue start; report and resynchronize on next blank.
				res.record(diag.New("vtt.cue", diag.KindCorrupt, track, ln.off, clock.Range{}, false, true, nil))
				continue
			}
			ln = lines[i]
			trimmed = strings.TrimSpace(ln.text)
		}
		i++
		timing, ok := splitTiming(trimmed)
		if !ok {
			res.record(diag.New("vtt.timing", diag.KindCorrupt, track, ln.off, clock.Range{}, false, true, nil))
			i = skipPayload(lines, i)
			continue
		}
		start, err := clock.ParseTimecode(timing[0])
		if err != nil {
			kind := diag.KindCorrupt
			if isOverflow(err) {
				kind = diag.KindOverflow
			}
			res.record(diag.New("vtt.timing", kind, track, ln.off, clock.Range{}, false, true, err))
			i = skipPayload(lines, i)
			continue
		}
		end, err := clock.ParseTimecode(timing[1])
		if err != nil {
			kind := diag.KindCorrupt
			if isOverflow(err) {
				kind = diag.KindOverflow
			}
			res.record(diag.New("vtt.timing", kind, track, ln.off, clock.Range{}, false, true, err))
			i = skipPayload(lines, i)
			continue
		}
		rng := clock.Range{Start: start, End: end}
		if end < start {
			res.record(diag.New("vtt.timing", diag.KindRegression, track, ln.off, rng, true, true, clock.ErrRegression))
			// A backwards cue cannot be trusted; skip its payload too.
			i = skipPayload(lines, i)
			continue
		}
		if end-start > clock.Ticks(maxSubtitleCueTicks) {
			// A cue longer than the archive timeline cannot be a real caption;
			// isolate it instead of letting a corrupt timestamp span the file.
			res.record(diag.New("vtt.timing", diag.KindOutOfRange, track, ln.off, rng, true, true, nil))
			i = skipPayload(lines, i)
			continue
		}
		// Collect payload until blank or EOF.
		var payload strings.Builder
		cueStartOff := ln.off
		payloadTruncated := false
		for i < len(lines) && strings.TrimSpace(lines[i].text) != "" {
			if payload.Len()+len(lines[i].text)+1 > maxSubtitleCueBytes {
				payloadTruncated = true
				break
			}
			if payload.Len() > 0 {
				payload.WriteByte('\n')
			}
			payload.WriteString(lines[i].text)
			i++
		}
		if payloadTruncated {
			res.record(diag.New("vtt.payload", diag.KindInvalidLength, track, cueStartOff, rng, true, true, nil))
			i = skipPayload(lines, i)
			continue
		}
		if len(res.Events) >= maxSubtitleEvents {
			res.record(diag.New("vtt.limit", diag.KindInvalidLength, track, cueStartOff, rng, true, false, nil))
			return
		}
		res.Events = append(res.Events, newSubtitleEvent(track, file, digest, rng, payload.String(), cueStartOff))
	}
}

func skipPayload(lines []line, i int) int {
	for i < len(lines) && strings.TrimSpace(lines[i].text) != "" {
		i++
	}
	return i
}

func newSubtitleEvent(track, file, digest string, rng clock.Range, text string, off int64) model.Event {
	return model.Event{
		Key:          model.NewKey(digest, track, model.TypeSubtitle, rng),
		SourceDigest: digest,
		Track:        track,
		Type:         model.TypeSubtitle,
		Range:        rng,
		Text:         text,
		File:         file,
		Offset:       off,
	}
}

func isTimingLine(s string) bool {
	return strings.Contains(s, "-->")
}

func splitTiming(s string) ([2]string, bool) {
	var out [2]string
	arrow := strings.Index(s, "-->")
	if arrow < 0 {
		return out, false
	}
	left := strings.TrimSpace(s[:arrow])
	right := s[arrow+3:]
	// VTT may append cue settings after the end timestamp; SRT appends nothing
	// but tolerates trailing whitespace. The end token is the first field.
	fields := strings.Fields(right)
	if len(fields) == 0 {
		return out, false
	}
	if left == "" || strings.ContainsAny(left, " \t") {
		return out, false
	}
	if !looksLikeTimecode(left) || !looksLikeTimecode(fields[0]) {
		return out, false
	}
	out[0], out[1] = left, fields[0]
	return out, true
}

func looksLikeTimecode(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && r != ':' && r != '.' && r != ',' {
			return false
		}
	}
	return true
}

func isOverflow(err error) bool {
	return errors.Is(err, clock.ErrOverflow)
}

// FormatSRTTime renders ticks as an SRT timestamp; exposed for tests and
// fixtures. It rounds down to the millisecond, which is lossless at 90 kHz.
func FormatSRTTime(t clock.Ticks) string {
	total := int64(t) / (clock.Timescale / 1000)
	ms := total % 1000
	total /= 1000
	sec := total % 60
	total /= 60
	min := total % 60
	hour := total / 60
	return pad(hour, 2) + ":" + pad(min, 2) + ":" + pad(sec, 2) + "," + pad(ms, 3)
}

// FormatVTTTime renders ticks as a WebVTT timestamp (dot separator).
func FormatVTTTime(t clock.Ticks) string {
	s := FormatSRTTime(t)
	return strings.Replace(s, ",", ".", 1)
}

func pad(v int64, width int) string {
	s := strconv.FormatInt(v, 10)
	for len(s) < width {
		s = "0" + s
	}
	return s
}

// MaxSubtitleEvents exposes the per-source event cap for callers that size
// buffers.
const MaxSubtitleEvents = maxSubtitleEvents
