// Package subtitle parses SRT and WebVTT cues into one normalized cue model
// and emits a truncated WebVTT track for delivery.
package subtitle

import (
	"fmt"
	"strings"

	"pairflow/internal/clock"
)

// Format identifies the source container syntax.
type Format string

const (
	FormatSRT Format = "srt"
	FormatVTT Format = "vtt"
)

// Cue is a normalized subtitle event on the shared media timeline.
// Start/End are exact 90 kHz ticks. SourceLine is the 1-based line of the
// cue's first byte, used both for error offsets and reproducibility.
type Cue struct {
	Track      string
	Index      int
	Start      int64
	End        int64
	Text       string
	Source     string
	SourceLine int
}

// Duration is the cue's exact span in ticks.
func (c Cue) Duration() int64 { return c.End - c.Start }

// ParseOptions controls source parsing.
type ParseOptions struct {
	// Source is the file identity recorded on cues and errors.
	Source string
	// Track is the track name; empty defaults to the source identity.
	Track string
	// Rate is the destination media rate. Cue text timestamps are wall
	// clock, so they convert to ticks without consulting it; the rate is
	// validated here and recorded for the caller.
	Rate clock.FrameRate
	// Format is detected from content when empty.
	Format Format
}

// ParseTimestamp reads "HH:MM:SS,mmm", "HH:MM:SS.mmm" or "MM:SS.mmm" as a
// wall-clock instant and returns exact 90 kHz ticks. Subtitle timestamps are
// not frame counts, so the conversion never involves a frame rate.
func ParseTimestamp(s string) (int64, error) {
	s = strings.TrimSpace(s)
	sep := strings.IndexAny(s, ",.")
	if sep < 0 {
		return 0, fmt.Errorf("timestamp %q is missing a millisecond separator", s)
	}
	base, frac := s[:sep], s[sep+1:]
	if len(frac) != 3 || !digitsOnly(frac) {
		return 0, fmt.Errorf("timestamp %q must carry exactly three millisecond digits", s)
	}
	ms := atoi3(frac)
	parts := strings.Split(base, ":")
	if len(parts) != 3 && len(parts) != 2 {
		return 0, fmt.Errorf("timestamp %q must be HH:MM:SS or MM:SS", s)
	}
	var h, m, sec int
	fields := []*int{&h, &m, &sec}
	if len(parts) == 2 {
		fields = []*int{&m, &sec}
	}
	for i, p := range parts {
		if len(p) == 0 || len(p) > 4 || !digitsOnly(p) {
			return 0, fmt.Errorf("timestamp %q has a non-digit or overlong field", s)
		}
		*fields[i] = atoiUpTo4(p)
	}
	if len(parts) == 2 {
		h = 0
	}
	if m > 59 || sec > 59 {
		return 0, fmt.Errorf("timestamp %q has out-of-range minutes/seconds", s)
	}
	seconds := int64(h)*3600 + int64(m)*60 + int64(sec)
	return seconds*clock.TickRate + int64(ms)*ticksPerMillisecond, nil
}

// ticksPerMillisecond is exact: 90000 ticks per second / 1000 ms.
const ticksPerMillisecond int64 = clock.TickRate / 1000

// ParseRange splits "start --> end" and returns exact ticks.
func ParseRange(line string) (int64, int64, error) {
	parts := strings.Split(line, "-->")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("time line %q must contain exactly one -->", line)
	}
	startText := strings.TrimSpace(parts[0])
	endText := strings.TrimSpace(parts[1])
	// WebVTT permits trailing cue settings after the end timestamp.
	if i := strings.IndexAny(endText, " \t"); i >= 0 {
		endText = endText[:i]
	}
	start, err := ParseTimestamp(startText)
	if err != nil {
		return 0, 0, fmt.Errorf("start: %w", err)
	}
	end, err := ParseTimestamp(endText)
	if err != nil {
		return 0, 0, fmt.Errorf("end: %w", err)
	}
	if end < start {
		return 0, 0, fmt.Errorf("reversed span %s -> %s", startText, endText)
	}
	if end == start {
		return 0, 0, fmt.Errorf("zero-length span %s", startText)
	}
	return start, end, nil
}

// NormalizeText collapses internal whitespace per line and trims edges,
// keeping line breaks as the only retained structure.
func NormalizeText(lines []string) string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, strings.Join(strings.Fields(l), " "))
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func digitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func atoi3(s string) int {
	return int(s[0]-'0')*100 + int(s[1]-'0')*10 + int(s[2]-'0')
}

func atoiUpTo4(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		n = n*10 + int(s[i]-'0')
	}
	return n
}
