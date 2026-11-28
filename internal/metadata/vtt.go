package metadata

// This file parses the textual payloads carried inside VTT and CHAP frames.
// Timing was resolved at the container layer; these helpers interpret the
// cue text and keep the original offsets attached by the caller.

import (
	"errors"
	"strconv"
	"strings"
)

// Cue is one parsed WebVTT cue with timings in shared 90 kHz ticks.
type Cue struct {
	Start     int64
	End       int64
	Text      string
	IsChapter bool
}

// ErrBadCue marks a payload that does not contain a valid timing line.
var ErrBadCue = errors.New("metadata: malformed WebVTT cue payload")

// ParseVTT parses a VTT-frame payload. A cue block looks like:
//
//	00:00:01.000 --> 00:00:02.500
//	first line
//	second line
//
// An optional leading "WEBVTT" banner and cue identifier lines are skipped.
// Chapter cues (from CHAP frames) are parsed with the same grammar and
// flagged via parseChapter.
func ParseVTT(payload string) ([]Cue, error) {
	var cues []Cue
	blocks := splitBlocks(payload)
	for _, block := range blocks {
		lines := strings.Split(block, "\n")
		timingIdx := -1
		for i, ln := range lines {
			if strings.Contains(ln, "-->") {
				timingIdx = i
				break
			}
		}
		if timingIdx < 0 {
			continue
		}
		start, end, err := parseTimingLine(lines[timingIdx])
		if err != nil {
			return nil, err
		}
		text := strings.TrimSpace(strings.Join(lines[timingIdx+1:], "\n"))
		cues = append(cues, Cue{Start: start, End: end, Text: text})
	}
	if len(cues) == 0 {
		return nil, ErrBadCue
	}
	return cues, nil
}

// ParseChapter parses a chapter payload; every returned cue is flagged.
func ParseChapter(payload string) ([]Cue, error) {
	cues, err := ParseVTT(payload)
	if err != nil {
		return nil, err
	}
	for i := range cues {
		cues[i].IsChapter = true
	}
	return cues, nil
}

func splitBlocks(payload string) []string {
	payload = strings.TrimSpace(strings.TrimPrefix(payload, "WEBVTT"))
	raw := strings.Split(payload, "\n\n")
	out := make([]string, 0, len(raw))
	for _, b := range raw {
		if strings.TrimSpace(b) != "" {
			out = append(out, b)
		}
	}
	return out
}

// parseTimingLine parses "HH:MM:SS.mmm --> HH:MM:SS.mmm [settings...]".
func parseTimingLine(line string) (start, end int64, err error) {
	parts := strings.SplitN(line, "-->", 2)
	if len(parts) != 2 {
		return 0, 0, ErrBadCue
	}
	left := strings.TrimSpace(parts[0])
	right := strings.TrimSpace(strings.Fields(parts[1])[0])
	if start, err = parseClock(left); err != nil {
		return 0, 0, err
	}
	if end, err = parseClock(right); err != nil {
		return 0, 0, err
	}
	if end < start {
		return 0, 0, errors.New("metadata: cue end precedes start")
	}
	return start, end, nil
}

// parseClock accepts "MM:SS.mmm" or "HH:MM:SS.mmm" and returns shared ticks.
func parseClock(s string) (int64, error) {
	fields := strings.Split(s, ":")
	if len(fields) != 2 && len(fields) != 3 {
		return 0, ErrBadCue
	}
	var hh, mm int64
	var secText string
	if len(fields) == 3 {
		v, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			return 0, ErrBadCue
		}
		hh = v
		mm, secText = mustInt(fields[1]), fields[2]
	} else {
		mm, secText = mustInt(fields[0]), fields[1]
	}
	secParts := strings.Split(secText, ".")
	if len(secParts) != 2 {
		return 0, ErrBadCue
	}
	ss, err := strconv.ParseInt(secParts[0], 10, 64)
	if err != nil {
		return 0, ErrBadCue
	}
	frac := secParts[1]
	if len(frac) > 3 {
		frac = frac[:3]
	}
	for len(frac) < 3 {
		frac += "0"
	}
	ms, err := strconv.ParseInt(frac, 10, 64)
	if err != nil {
		return 0, ErrBadCue
	}
	totalMs := ((hh*60+mm)*60+ss)*1000 + ms
	return totalMs * 90, nil // 90 ticks per millisecond
}

func mustInt(s string) int64 {
	v, _ := strconv.ParseInt(s, 10, 64)
	return v
}
