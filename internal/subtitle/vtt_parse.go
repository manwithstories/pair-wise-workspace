package subtitle

import (
	"strings"
)

// parseVTT reads WebVTT blocks. Identifiers, NOTE/STYLE/REGION blocks and
// cue settings are skipped; payload text is preserved line-for-line.
func parseVTT(text string, opt ParseOptions) ([]Cue, error) {
	lines := strings.Split(text, "\n")
	cues := make([]Cue, 0)
	i := 0
	// Header line plus its metadata until the first blank line.
	if !strings.HasPrefix(strings.TrimSpace(lines[0]), "WEBVTT") {
		return nil, srtError(opt, 1, "E_VTT_HEADER", "missing WEBVTT header")
	}
	i = 1
	for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
		i++
	}
	for i < len(lines) {
		for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
			i++
		}
		if i >= len(lines) {
			break
		}
		blockLine := i + 1
		head := strings.TrimSpace(lines[i])
		upper := strings.ToUpper(head)
		if strings.HasPrefix(upper, "NOTE") || strings.HasPrefix(upper, "STYLE") ||
			strings.HasPrefix(upper, "REGION") {
			i++
			for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
				i++
			}
			continue
		}
		// An identifier line is any non-time line directly preceding -->.
		// A trailing identifier with no following time line is truncation.
		if !strings.Contains(head, "-->") {
			i++
			if i >= len(lines) || strings.TrimSpace(lines[i]) == "" {
				return cues, srtError(opt, blockLine, "E_VTT_TRUNCATED",
					"identifier %q has no time line", head)
			}
		}
		timeLine := strings.TrimSpace(lines[i])
		start, end, err := ParseRange(timeLine)
		if err != nil {
			return cues, srtError(opt, i+1, "E_VTT_TIME", "%v", err)
		}
		i++
		var body []string
		for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
			body = append(body, lines[i])
			i++
		}
		if len(body) == 0 {
			return cues, srtError(opt, blockLine, "E_VTT_EMPTY",
				"cue at %d has an empty body", blockLine)
		}
		cues = append(cues, Cue{
			Track:      opt.Track,
			Index:      len(cues),
			Start:      start,
			End:        end,
			Text:       NormalizeText(body),
			Source:     opt.Source,
			SourceLine: blockLine,
		})
	}
	if len(cues) == 0 {
		return nil, srtError(opt, 1, "E_VTT_EMPTY", "file contains no cues")
	}
	return cues, nil
}
