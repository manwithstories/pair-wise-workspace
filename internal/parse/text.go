package parse

import (
	"bufio"
	"fmt"
	"strconv"
	"strings"

	"metaflow/internal/model"
)

// parseWebVTT streams a WebVTT file. Cue timings use "HH:MM:SS.mmm" or
// "MM:SS.mmm" and are converted to source nanoseconds with the track
// timescale; the sample timescale of the text format is 1000 by convention,
// which the manifest fixture declares. Byte offsets are the absolute position
// of the timing line, the cue's authoritative anchor.
func parseWebVTT(s *source, br *bufio.Reader, emit Emitter) error {
	lr := newLineReader(s, br)
	var seq int64
	seenHeader := false
	for {
		line, off, _, err := lr.Next()
		if err != nil {
			if err == errEOF {
				if !seenHeader {
					return errAt(s.trackID, model.CodeMalformedRecord, off, "missing WEBVTT header", nil)
				}
				return nil
			}
			return err
		}
		text := string(line)
		if strings.TrimSpace(text) == "" {
			continue
		}
		if !seenHeader {
			if !strings.HasPrefix(text, "WEBVTT") {
				return errAt(s.trackID, model.CodeMalformedRecord, off, "missing WEBVTT header", nil)
			}
			seenHeader = true
			continue
		}
		if !strings.Contains(text, "-->") {
			// Could be a cue identifier; the timing line is validated when
			// it arrives. Only the timing line carries time.
			continue
		}
		start, end, derr := parseCueTiming(text)
		if derr != nil {
			return errAt(s.trackID, model.CodeMalformedRecord, off, derr.Error(), nil)
		}
		if end < start {
			return errAt(s.trackID, model.CodeMalformedRecord, off, "cue end precedes start", nil)
		}
		seq++
		rec := model.Record{
			TrackID:      s.trackID,
			Kind:         model.KindCue,
			Seq:          seq,
			SourceOffset: off,
			SourceEnd:    off + int64(len(line)) + 1,
			SourceNs:     start,
			DurationNs:   end - start,
			Summary:      "cue " + strings.TrimSpace(text),
		}
		if err := emit(rec); err != nil {
			return err
		}
	}
}

// parseCueTiming converts "a --> b [settings]" into source nanoseconds.
func parseCueTiming(line string) (int64, int64, error) {
	parts := strings.SplitN(line, "-->", 2)
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid cue timing %q", line)
	}
	startText := strings.TrimSpace(parts[0])
	fields := strings.Fields(strings.TrimSpace(parts[1]))
	if len(fields) == 0 {
		return 0, 0, fmt.Errorf("missing cue end in %q", line)
	}
	start, err := parseVTTTime(startText)
	if err != nil {
		return 0, 0, err
	}
	end, err := parseVTTTime(fields[0])
	if err != nil {
		return 0, 0, err
	}
	return start, end, nil
}

// parseVTTTime accepts [HH:]MM:SS[.mmm] and returns milliseconds as
// nanoseconds on the program time base. WebVTT is defined in milliseconds, so
// the fixed 1e6 multiplier is exact and keeps the text path integral.
func parseVTTTime(v string) (int64, error) {
	segs := strings.Split(v, ":")
	if len(segs) != 2 && len(segs) != 3 {
		return 0, fmt.Errorf("invalid WebVTT timestamp %q", v)
	}
	secPart := segs[len(segs)-1]
	dot := strings.IndexByte(secPart, '.')
	if dot < 0 {
		return 0, fmt.Errorf("timestamp %q must be HH:MM:SS.mmm or MM:SS.mmm", v)
	}
	frac := secPart[dot+1:]
	if len(frac) != 3 {
		return 0, fmt.Errorf("timestamp %q must have exactly millisecond precision", v)
	}
	ms, err := strconv.ParseInt(frac, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid milliseconds in %q", v)
	}
	secPart = secPart[:dot]
	secs, err := strconv.ParseInt(secPart, 10, 64)
	if err != nil || secs < 0 {
		return 0, fmt.Errorf("invalid seconds in %q", v)
	}
	mins, err := strconv.ParseInt(segs[len(segs)-2], 10, 64)
	if err != nil || mins < 0 {
		return 0, fmt.Errorf("invalid minutes in %q", v)
	}
	hours := int64(0)
	if len(segs) == 3 {
		hours, err = strconv.ParseInt(segs[0], 10, 64)
		if err != nil || hours < 0 {
			return 0, fmt.Errorf("invalid hours in %q", v)
		}
	}
	totalMs := ((hours*60+mins)*60+secs)*1000 + ms
	return totalMs * 1_000_000, nil
}
