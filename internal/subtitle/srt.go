// Package subtitle parses SRT and WebVTT cues incrementally across arbitrary
// read chunks, records bad timestamps with their byte offset, and splits cues
// across segment boundaries.
package subtitle

import (
	"fmt"
	"strconv"
	"strings"

	"relaycheck/internal/clock"
)

// Cue is one subtitle cue on the program timeline.
type Cue struct {
	Start clock.Rational
	End   clock.Rational
	Text  string
}

// block is a blank-line-separated group of lines with absolute byte offsets.
type block struct {
	off   int64   // offset of the first line
	lines []string
	offs  []int64 // per-line absolute offsets
}

// blockParser splits a byte stream into blocks across arbitrary chunk
// boundaries. Memory is bounded by the largest single line plus one block.
type blockParser struct {
	buf    []byte
	offset int64 // absolute offset of buf[0]
	cur    []string
	offs   []int64
	curOff int64
}

func (b *blockParser) feed(data []byte) []block {
	b.buf = append(b.buf, data...)
	var out []block
	for {
		i := indexByte(b.buf, '\n')
		if i < 0 {
			break
		}
		line := strings.TrimRight(string(b.buf[:i]), "\r")
		start := b.offset
		b.buf = b.buf[i+1:]
		b.offset += int64(i) + 1
		if strings.TrimSpace(line) == "" {
			if len(b.cur) > 0 {
				out = append(out, block{off: b.curOff, lines: b.cur, offs: b.offs})
				b.cur, b.offs = nil, nil
			}
			continue
		}
		if len(b.cur) == 0 {
			b.curOff = start
		}
		b.cur = append(b.cur, line)
		b.offs = append(b.offs, start)
	}
	return out
}

// finish flushes any remaining buffered bytes as a final (possibly
// truncated) line and closes the current block.
func (b *blockParser) finish() []block {
	if len(b.buf) > 0 {
		line := strings.TrimRight(string(b.buf), "\r")
		start := b.offset
		b.buf = nil
		if strings.TrimSpace(line) != "" {
			if len(b.cur) == 0 {
				b.curOff = start
			}
			b.cur = append(b.cur, line)
			b.offs = append(b.offs, start)
		}
	}
	if len(b.cur) == 0 {
		return nil
	}
	blk := block{off: b.curOff, lines: b.cur, offs: b.offs}
	b.cur, b.offs = nil, nil
	return []block{blk}
}

func indexByte(s []byte, c byte) int {
	for i, b := range s {
		if b == c {
			return i
		}
	}
	return -1
}

// SRTParser incrementally parses SRT cues. Cues with bad timestamps are
// recorded in Errors with their byte offset and skipped; later cues keep
// parsing.
type SRTParser struct {
	Node   string
	Track  string
	bp     blockParser
	Errors []clock.Error
	cues   []Cue
}

// NewSRTParser builds a parser attributing errors to node/track.
func NewSRTParser(node, track string) *SRTParser {
	return &SRTParser{Node: node, Track: track}
}

// Write feeds a chunk of SRT data.
func (p *SRTParser) Write(data []byte) {
	for _, blk := range p.bp.feed(data) {
		p.handle(blk)
	}
}

// Close flushes the parser, processing any truncated trailing block.
func (p *SRTParser) Close() {
	for _, blk := range p.bp.finish() {
		p.handle(blk)
	}
}

func (p *SRTParser) handle(blk block) {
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
	start, end, err := parseSRTRange(blk.lines[tsLine])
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
func (p *SRTParser) Cues() []Cue {
	out := p.cues
	p.cues = nil
	return out
}

// parseSRTRange parses "HH:MM:SS,mmm --> HH:MM:SS,mmm".
func parseSRTRange(line string) (clock.Rational, clock.Rational, error) {
	parts := strings.Split(line, "-->")
	if len(parts) != 2 {
		return clock.Rational{}, clock.Rational{}, fmt.Errorf("malformed range %q", line)
	}
	start, err := parseTimestamp(strings.TrimSpace(parts[0]), ',')
	if err != nil {
		return clock.Rational{}, clock.Rational{}, fmt.Errorf("start: %v", err)
	}
	end, err := parseTimestamp(strings.TrimSpace(parts[1]), ',')
	if err != nil {
		return clock.Rational{}, clock.Rational{}, fmt.Errorf("end: %v", err)
	}
	return start, end, nil
}

// parseTimestamp parses "HH:MM:SS<sep>mmm" (sep ',' for SRT, '.' for VTT)
// into exact milliseconds as a rational number of seconds.
func parseTimestamp(s string, sep byte) (clock.Rational, error) {
	s = strings.TrimSpace(s)
	main, ms, found := strings.Cut(s, string(sep))
	if !found || len(ms) != 3 {
		return clock.Rational{}, fmt.Errorf("bad timestamp %q", s)
	}
	msv, err := strconv.ParseInt(ms, 10, 64)
	if err != nil {
		return clock.Rational{}, fmt.Errorf("bad millis in %q", s)
	}
	fields := strings.Split(main, ":")
	if len(fields) != 3 {
		return clock.Rational{}, fmt.Errorf("bad timestamp %q", s)
	}
	var h, m, sec int64
	if h, err = strconv.ParseInt(fields[0], 10, 64); err != nil {
		return clock.Rational{}, fmt.Errorf("bad hours in %q", s)
	}
	if m, err = strconv.ParseInt(fields[1], 10, 64); err != nil || m >= 60 {
		return clock.Rational{}, fmt.Errorf("bad minutes in %q", s)
	}
	if sec, err = strconv.ParseInt(fields[2], 10, 64); err != nil || sec >= 60 {
		return clock.Rational{}, fmt.Errorf("bad seconds in %q", s)
	}
	return clock.R(((h*60+m)*60+sec)*1000+msv, 1000), nil
}

// SplitCues assigns cues to segments bounded by cuts (len(cuts) boundaries
// define len(cuts)-1 segments). A cue spanning a boundary is split: each
// overlapping segment gets a copy clamped to the segment range.
func SplitCues(cues []Cue, cuts []clock.Rational) [][]Cue {
	n := len(cuts) - 1
	out := make([][]Cue, n)
	for _, c := range cues {
		for i := 0; i < n; i++ {
			lo, hi := cuts[i], cuts[i+1]
			if c.Start.Cmp(hi) >= 0 || c.End.Cmp(lo) <= 0 {
				continue
			}
			sc := c
			if sc.Start.Cmp(lo) < 0 {
				sc.Start = lo
			}
			if sc.End.Cmp(hi) > 0 {
				sc.End = hi
			}
			out[i] = append(out[i], sc)
		}
	}
	return out
}
