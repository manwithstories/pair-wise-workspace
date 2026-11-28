package subtitle

import (
	"strings"

	"pairflow/internal/fault"
)

// Parse auto-detects SRT vs WebVTT and returns cues in source order.
// Every rejection is a fault.Error at stage parse carrying the 1-based
// source line of the offending cue.
func Parse(data []byte, opt ParseOptions) ([]Cue, error) {
	if opt.Source == "" {
		opt.Source = "<memory>"
	}
	if opt.Track == "" {
		opt.Track = opt.Source
	}
	if opt.Rate.TicksPerFrame <= 0 {
		return nil, fault.New(fault.StageParse, "E_RATE", opt.Source, 1, opt.Track,
			"frame rate is required for subtitle parsing")
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	format := opt.Format
	if format == "" {
		if strings.HasPrefix(strings.TrimSpace(text), "WEBVTT") {
			format = FormatVTT
		} else {
			format = FormatSRT
		}
	}
	switch format {
	case FormatSRT:
		return parseSRT(text, opt)
	case FormatVTT:
		return parseVTT(text, opt)
	default:
		return nil, fault.New(fault.StageParse, "E_FORMAT", opt.Source, 1, opt.Track,
			"unknown subtitle format %q", format)
	}
}
