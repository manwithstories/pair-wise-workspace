package subtitle

import (
	"bytes"
	"fmt"
	"sort"
	"strings"

	"pairflow/internal/clock"
)

// VTTOutput is a normalized, truncated WebVTT delivery track.
type VTTOutput struct {
	Data        []byte
	CueCount    int
	Truncated   int
	SkewTicks   int64
	FirstTick   int64
	LastEndTick int64
}

// RenderVTT writes a normalized WebVTT track truncated at limit ticks.
// Cues are sorted by start, then track, then end so the output is stable
// across runs. A cue crossing the limit is cut to the limit and counted.
//
// Timestamps render at millisecond resolution; the ticks lost to flooring
// are reported in SkewTicks so the manifest can prove alignment.
func RenderVTT(cues []Cue, limit int64) VTTOutput {
	sorted := make([]Cue, len(cues))
	copy(sorted, cues)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Start != sorted[j].Start {
			return sorted[i].Start < sorted[j].Start
		}
		if sorted[i].Track != sorted[j].Track {
			return sorted[i].Track < sorted[j].Track
		}
		return sorted[i].End < sorted[j].End
	})

	var out VTTOutput
	var buf bytes.Buffer
	buf.WriteString("WEBVTT\n")
	first := int64(-1)
	for _, c := range sorted {
		if c.Start < 0 || c.Start >= limit || c.End <= c.Start {
			continue
		}
		end := c.End
		if end > limit {
			end = limit
			out.Truncated++
		}
		if end <= c.Start {
			continue
		}
		st, cutS := formatVTTTimestamp(c.Start)
		et, cutE := formatVTTTimestamp(end)
		out.SkewTicks += cutS + cutE
		out.CueCount++
		if first < 0 {
			first = c.Start
		}
		out.LastEndTick = end
		fmt.Fprintf(&buf, "\n%s --> %s\n%s\n", st, et, sanitizeVTTText(c.Text))
	}
	if first < 0 {
		first = 0
	}
	out.FirstTick = first
	out.Data = buf.Bytes()
	return out
}

// formatVTTTimestamp renders ticks as HH:MM:SS.mmm. The returned cut is the
// number of ticks lost to millisecond flooring, always below 90.
func formatVTTTimestamp(ticks int64) (string, int64) {
	ms := ticks / ticksPerMillisecond
	cut := ticks - ms*ticksPerMillisecond
	sec := ms / 1000
	return fmt.Sprintf("%02d:%02d:%02d.%03d",
		sec/3600, (sec%3600)/60, sec%60, ms%1000), cut
}

func sanitizeVTTText(text string) string {
	return strings.ReplaceAll(text, "-->", "->")
}

// CueAt returns cues active at tick t, ordered by track name.
func CueAt(cues []Cue, t int64) []Cue {
	var hit []Cue
	for _, c := range cues {
		if c.Start <= t && t < c.End {
			hit = append(hit, c)
		}
	}
	sort.SliceStable(hit, func(i, j int) bool { return hit[i].Track < hit[j].Track })
	return hit
}

// RateHint reports whether a cue boundary lands on a frame grid. It surfaces
// a mismatched rate declaration without altering stored tick values.
func RateHint(c Cue, rate clock.FrameRate) error {
	for _, v := range []struct {
		name  string
		ticks int64
	}{{"start", c.Start}, {"end", c.End}} {
		if v.ticks%rate.TicksPerFrame != 0 {
			return fmt.Errorf("cue %d %s %d ticks is off the %s frame grid",
				c.Index, v.name, v.ticks, rate)
		}
	}
	return nil
}
