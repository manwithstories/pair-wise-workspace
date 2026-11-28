package subtitle

import (
	"fmt"
	"strings"

	"relaycheck/internal/clock"
)

// VTTParser incrementally parses WebVTT across arbitrary read chunks. The
// WEBVTT header block is consumed; cues with bad or truncated timestamps are
// recorded in Errors with their byte offset and skipped, and parsing resumes
// at the next cue.
type VTTParser struct {
	Node   string
	Track  string
	bp     blockParser
	header bool
	Errors []clock.Error
	cues   []Cue
}

// NewVTTParser builds a parser attributing errors to node/track.
func NewVTTParser(node, track string) *VTTParser {
	return &VTTParser{Node: node, Track: track}
}

// Write feeds a chunk of WebVTT data.
func (p *VTTParser) Write(data []byte) {
	for _, blk := range p.bp.feed(data) {
		p.handle(blk)
	}
}

// Close flushes the parser; a truncated trailing block is processed and its
// cue, if malformed, is recorded as an error.
func (p *VTTParser) Close() {
	for _, blk := range p.bp.finish() {
		p.handle(blk)
	}
}

func (p *VTTParser) handle(blk block) {
	if !p.header {
		p.header = true
		if strings.HasPrefix(blk.lines[0], "WEBVTT") {
			return
		}
		p.Errors = append(p.Errors, clock.Error{
			Node: p.Node, Track: p.Track, Offset: clock.R(blk.off, 1),
			Code: "BAD_HEADER", Detail: "missing WEBVTT header",
		})
	}
	tsLine, tsOff := -1, int64(0)
	for i, ln := range blk.lines {
		if strings.Contains(ln, "-->") {
			tsLine, tsOff = i, blk.offs[i]
			break
		}
	}
	if tsLine < 0 {
		p.Errors = append(p.Errors, clock.Error{
			Node: p.Node, Track: p.Track, Offset: clock.R(blk.off, 1),
			Code: "BAD_TIMESTAMP", Detail: "no --> line: " + strings.Join(blk.lines, " / "),
		})
		return
	}
	start, end, err := parseVTTRange(blk.lines[tsLine])
	if err != nil {
		p.Errors = append(p.Errors, clock.Error{
			Node: p.Node, Track: p.Track, Offset: clock.R(tsOff, 1),
			Code: "BAD_TIMESTAMP", Detail: err.Error(),
		})
		return
	}
	text := strings.Join(blk.lines[tsLine+1:], "\n")
	p.cues = append(p.cues, Cue{Start: start, End: end, Text: text})
}

// Cues drains the parsed cues.
func (p *VTTParser) Cues() []Cue {
	out := p.cues
	p.cues = nil
	return out
}

// parseVTTRange parses "start --> end" with optional cue settings after the
// end timestamp. VTT timestamps are "HH:MM:SS.mmm" or "MM:SS.mmm".
func parseVTTRange(line string) (clock.Rational, clock.Rational, error) {
	parts := strings.Split(line, "-->")
	if len(parts) != 2 {
		return clock.Rational{}, clock.Rational{}, fmt.Errorf("malformed range %q", line)
	}
	start, err := parseVTTTime(strings.TrimSpace(parts[0]))
	if err != nil {
		return clock.Rational{}, clock.Rational{}, fmt.Errorf("start: %v", err)
	}
	// Drop cue settings: the end timestamp is the first field after "-->".
	endField := strings.Fields(strings.TrimSpace(parts[1]))
	if len(endField) == 0 {
		return clock.Rational{}, clock.Rational{}, fmt.Errorf("missing end in %q", line)
	}
	end, err := parseVTTTime(endField[0])
	if err != nil {
		return clock.Rational{}, clock.Rational{}, fmt.Errorf("end: %v", err)
	}
	return start, end, nil
}

func parseVTTTime(s string) (clock.Rational, error) {
	if strings.Count(s, ":") == 1 {
		s = "00:" + s
	}
	return parseTimestamp(s, '.')
}

// FormatVTTTime renders exact program seconds as a VTT timestamp.
func FormatVTTTime(t clock.Rational) string {
	ms := t.Mul(clock.R(1000, 1))
	total := ms.Num / ms.Den
	h := total / 3_600_000
	m := (total / 60_000) % 60
	s := (total / 1000) % 60
	milli := total % 1000
	return fmt.Sprintf("%02d:%02d:%02d.%03d", h, m, s, milli)
}

// RenderVTT renders cues as a standalone WebVTT document, rebasing cue times
// by subtracting base (the segment start) so each segment starts near zero.
func RenderVTT(cues []Cue, base clock.Rational) string {
	var b strings.Builder
	b.WriteString("WEBVTT\n")
	for _, c := range cues {
		b.WriteString("\n")
		b.WriteString(FormatVTTTime(c.Start.Sub(base)) + " --> " + FormatVTTTime(c.End.Sub(base)) + "\n")
		b.WriteString(c.Text + "\n")
	}
	return b.String()
}
