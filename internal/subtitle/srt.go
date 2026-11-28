package subtitle

import (
	"fmt"
	"strconv"
	"strings"

	"pairflow/internal/fault"
)

// parseSRT reads SubRip blocks: optional counter, a time line with a comma
// millisecond separator, then one or more text lines separated by blanks.
func parseSRT(text string, opt ParseOptions) ([]Cue, error) {
	lines := strings.Split(text, "\n")
	var cues []Cue
	i := 0
	for i < len(lines) {
		for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
			i++
		}
		if i >= len(lines) {
			break
		}
		cueStart := i
		counterLine := strings.TrimSpace(lines[i])
		if n, err := strconv.Atoi(counterLine); err == nil && n >= 0 {
			i++
			for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
				i++
			}
			if i >= len(lines) {
				return cues, srtError(opt, cueStart+1, "E_SRT_TRUNCATED",
					"cue %d has a counter but no time line", n)
			}
		}
		start, end, err := ParseRange(lines[i])
		if err != nil {
			return cues, srtError(opt, i+1, "E_SRT_TIME", "%v", err)
		}
		i++
		var body []string
		for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
			body = append(body, lines[i])
			i++
		}
		if len(body) == 0 {
			return cues, srtError(opt, cueStart+1, "E_SRT_EMPTY", "cue has an empty body")
		}
		cues = append(cues, Cue{
			Track:      opt.Track,
			Index:      len(cues),
			Start:      start,
			End:        end,
			Text:       NormalizeText(body),
			Source:     opt.Source,
			SourceLine: cueStart + 1,
		})
	}
	if len(cues) == 0 {
		return nil, srtError(opt, 1, "E_SRT_EMPTY", "file contains no cues")
	}
	return cues, nil
}

func srtError(opt ParseOptions, line int, code, format string, args ...any) *fault.Error {
	return fault.New(fault.StageParse, code, opt.Source, int64(line), opt.Track, format, args...).
		WithDetail(fmt.Sprintf("line %d", line))
}
