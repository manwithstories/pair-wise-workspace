package manifest

import (
	"encoding/xml"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"relayforge/internal/timebase"
)

// ParseDASHFile parses an MPD from the local bundle.
func ParseDASHFile(root, relPath string, limits Limits) ([]Rendition, []*timebase.Fault, error) {
	lim := limits.clamp()
	joined, abs, err := SecurePath(root, "", relPath)
	if err != nil {
		return nil, nil, err
	}
	data, err := readBounded(abs, lim.ManifestBytes)
	if err != nil {
		return nil, nil, err
	}
	return ParseDASHBytes(joined, data, lim)
}

// ParseDASHBytes parses MPD bytes. source is the bundle-relative MPD path and
// seeds both BaseURL resolution and diagnostics.
func ParseDASHBytes(source string, data []byte, lim Limits) ([]Rendition, []*timebase.Fault, error) {
	lim = lim.clamp()
	var doc mpdDoc
	dec := xml.NewDecoder(strings.NewReader(string(data)))
	dec.Strict = true
	if err := dec.Decode(&doc); err != nil {
		return nil, nil, timebase.Wrap(err, timebase.StageParse, "dash-decode", "decode %s", source)
	}
	if len(doc.Periods) == 0 {
		return nil, nil, timebase.New(timebase.StageParse, "dash-no-period", "%s: MPD has no Period", source)
	}
	if len(doc.Periods) > 1 {
		return nil, nil, timebase.New(timebase.StageParse, "dash-multi-period",
			"%s: %d Periods; relay requires a single presentation period", source, len(doc.Periods))
	}
	period := doc.Periods[0]
	periodDur := doc.MediaPresentationDuration
	if period.Duration != "" {
		periodDur = period.Duration
	}
	var periodDuration timebase.Duration
	if periodDur != "" {
		d, err := parseDASHDuration(periodDur)
		if err != nil {
			return nil, nil, timebase.Wrap(err, timebase.StageParse, "dash-duration", "%s: presentation duration", source)
		}
		periodDuration = d
	}
	if len(period.AdaptationSets) == 0 {
		return nil, nil, timebase.New(timebase.StageParse, "dash-no-adaptation", "%s: Period has no AdaptationSet", source)
	}
	if len(period.AdaptationSets) > lim.Renditions {
		return nil, nil, timebase.New(timebase.StageParse, "dash-renditions-limit",
			"%s: %d adaptation sets exceed limit %d", source, len(period.AdaptationSets), lim.Renditions)
	}
	var out []Rendition
	var warnings []*timebase.Fault
	seenID := map[string]bool{}
	for _, as := range period.AdaptationSets {
		track := dashTrack(as)
		for _, rep := range as.Representations {
			if rep.ID == "" {
				return nil, nil, timebase.New(timebase.StageParse, "dash-rep-id",
					"%s: Representation without id in AdaptationSet %q", source, as.ID)
			}
			if seenID[rep.ID] {
				return nil, nil, timebase.New(timebase.StageParse, "dash-rep-duplicate",
					"%s: Representation id %q appears twice", source, rep.ID)
			}
			seenID[rep.ID] = true
			tpl := mpdSegmentTemplate{}
			if rep.SegmentTemplate != nil {
				tpl = *rep.SegmentTemplate
			}
			tpl = tpl.merge(as.SegmentTemplate)
			rend, faults, err := buildDASHRendition(source, period.BaseURL, as, rep, tpl, track, periodDuration, lim)
			if err != nil {
				// One broken representation is quarantined; siblings survive.
				warnings = append(warnings, errFault(err, track, rep.ID))
				continue
			}
			out = append(out, rend)
			warnings = append(warnings, faults...)
		}
	}
	if len(out) == 0 {
		// Surface the concrete cause rather than a generic "empty": the first
		// blocked representation is what an operator must fix.
		if len(warnings) > 0 {
			return out, warnings, timebase.New(timebase.StageParse, "dash-empty",
				"%s: no usable Representation: %s", source, warnings[0].Error())
		}
		return out, warnings, timebase.New(timebase.StageParse, "dash-empty",
			"%s: no usable Representation", source)
	}
	return out, warnings, nil
}

func dashTrack(as mpdAdaptationSet) string {
	ct := strings.ToLower(as.ContentType)
	mt := strings.ToLower(as.MimeType)
	switch {
	case strings.Contains(ct, "audio") || strings.HasPrefix(mt, "audio/"):
		return TrackAudio
	case strings.Contains(ct, "video") || strings.HasPrefix(mt, "video/"):
		return TrackVideo
	}
	return TrackVideo
}

func buildDASHRendition(source, baseURL string, as mpdAdaptationSet, rep mpdRepresentation,
	tpl mpdSegmentTemplate, track string, periodDuration timebase.Duration, lim Limits) (Rendition, []*timebase.Fault, error) {
	rend := Rendition{
		ID:        rep.ID,
		Name:      rep.ID,
		Track:     track,
		Kind:      KindDASH,
		Source:    source,
		Codecs:    rep.Codecs,
		Bandwidth: rep.Bandwidth,
		Language:  as.Lang,
	}
	if rend.Codecs == "" {
		rend.Codecs = as.CodecsAttr
	}
	if tpl.Media == "" {
		return rend, nil, timebase.New(timebase.StageParse, "dash-template-missing",
			"%s: Representation %q has no SegmentTemplate@media", source, rep.ID).
			WithLocation(track, rep.ID, 0)
	}
	timescale := int64(1)
	if tpl.Timescale != "" {
		ts, err := strconv.ParseInt(tpl.Timescale, 10, 64)
		if err != nil {
			return rend, nil, timebase.New(timebase.StageParse, "dash-timescale-invalid",
				"%s: Representation %q timescale %q is not an integer", source, rep.ID, tpl.Timescale).
				WithLocation(track, rep.ID, 0)
		}
		if ts <= 0 {
			return rend, nil, timebase.New(timebase.StageParse, "dash-timescale-invalid",
				"%s: Representation %q timescale must be positive, got %d", source, rep.ID, ts).
				WithLocation(track, rep.ID, 0)
		}
		timescale = ts
	}
	var pto timebase.Duration
	if tpl.PresentationTimeOffset != "" {
		ticks, err := strconv.ParseInt(tpl.PresentationTimeOffset, 10, 64)
		if err != nil || ticks < 0 {
			return rend, nil, timebase.New(timebase.StageParse, "dash-pto-invalid",
				"%s: Representation %q presentationTimeOffset %q is invalid", source, rep.ID, tpl.PresentationTimeOffset).
				WithLocation(track, rep.ID, 0)
		}
		pto, err = timebase.FromTicks(ticks, timescale)
		if err != nil {
			return rend, nil, timebase.Wrap(err, timebase.StageParse, "dash-pto-invalid",
				"%s: Representation %q presentationTimeOffset", source, rep.ID).WithLocation(track, rep.ID, 0)
		}
	}
	startNumber := int64(1)
	if tpl.StartNumber != "" {
		sn, err := strconv.ParseInt(tpl.StartNumber, 10, 64)
		if err != nil || sn < 0 {
			return rend, nil, timebase.New(timebase.StageParse, "dash-start-number",
				"%s: Representation %q startNumber %q is invalid", source, rep.ID, tpl.StartNumber).
				WithLocation(track, rep.ID, 0)
		}
		startNumber = sn
	}
	baseDir := source
	if baseURL != "" {
		joined, err := LexicalRel(source, baseURL)
		if err != nil {
			return rend, nil, enrichFault(err, track, rep.ID, 0)
		}
		baseDir = joined
	}
	if tpl.SegmentTimeline != nil {
		segs, err := expandTimeline(source, baseDir, rep.ID, tpl, timescale, pto, startNumber, track, lim)
		if err != nil {
			return rend, nil, err
		}
		rend.Segments = segs
	} else {
		if tpl.Duration == "" {
			return rend, nil, timebase.New(timebase.StageParse, "dash-duration-missing",
				"%s: Representation %q has neither SegmentTimeline nor @duration", source, rep.ID).
				WithLocation(track, rep.ID, 0)
		}
		if periodDuration <= 0 {
			return rend, nil, timebase.New(timebase.StageParse, "dash-period-duration",
				"%s: Representation %q uses @duration but the Period has no duration", source, rep.ID).
				WithLocation(track, rep.ID, 0)
		}
		segs, err := expandFixedDuration(source, baseDir, rep.ID, tpl, timescale, pto, startNumber, track, periodDuration, lim)
		if err != nil {
			return rend, nil, err
		}
		rend.Segments = segs
	}
	if len(rend.Segments) == 0 {
		return rend, nil, timebase.New(timebase.StageParse, "dash-empty",
			"%s: Representation %q has no segments", source, rep.ID).WithLocation(track, rep.ID, 0)
	}
	return rend, nil, nil
}

func parseDASHDuration(lit string) (timebase.Duration, error) {
	// ISO 8601 durations such as PT1H2M3.5S. Only the subset we emit and test
	// is accepted; anything else is rejected rather than guessed.
	lit = strings.TrimSpace(lit)
	if !strings.HasPrefix(lit, "PT") {
		return 0, timebase.New(timebase.StageParse, "dash-duration-format", "unsupported duration %q", lit)
	}
	body := lit[2:]
	var total timebase.Duration
	num := ""
	sawUnit := false
	for i := 0; i < len(body); i++ {
		c := body[i]
		if (c >= '0' && c <= '9') || c == '.' {
			num += string(c)
			continue
		}
		if num == "" {
			return 0, timebase.New(timebase.StageParse, "dash-duration-format", "unsupported duration %q", lit)
		}
		unit := timebase.Duration(0)
		switch c {
		case 'H':
			unit = timebase.Duration(timebase.NanosPerSecond) * 3600
		case 'M':
			unit = timebase.Duration(timebase.NanosPerSecond) * 60
		case 'S':
			unit = timebase.Duration(timebase.NanosPerSecond)
		default:
			return 0, timebase.New(timebase.StageParse, "dash-duration-format", "unsupported duration unit %q in %q", c, lit)
		}
		val, err := timebase.ParseDecimalSeconds(num)
		if err != nil {
			return 0, err
		}
		total += val * unit
		num = ""
		sawUnit = true
	}
	if num != "" || !sawUnit {
		return 0, timebase.New(timebase.StageParse, "dash-duration-format", "unsupported duration %q", lit)
	}
	return total, nil
}

// segmentRef builds and validates a media URI from a template.
func segmentRef(source, baseDir, repID, media string, number, ticks, bandwidth int64) (string, error) {
	uri, err := applyMediaTemplate(media, repID, number, ticks, bandwidth)
	if err != nil {
		return "", err
	}
	return LexicalRel(baseDir, uri)
}

var templateVar = regexp.MustCompile(`\$([A-Za-z]+)(?:%0([0-9]+)d)?\$`)

// applyMediaTemplate substitutes the four DASH segment-template identifiers.
// Unknown identifiers and malformed format specs are rejected: a wrong URI
// would otherwise surface much later as a missing-segment fault.
func applyMediaTemplate(media, repID string, number, ticks, bandwidth int64) (string, error) {
	var firstErr error
	out := templateVar.ReplaceAllStringFunc(media, func(match string) string {
		sub := templateVar.FindStringSubmatch(match)
		name, width := sub[1], sub[2]
		var value string
		switch name {
		case "RepresentationID":
			if width != "" {
				firstErr = timebase.New(timebase.StageParse, "dash-template-format",
					"$RepresentationID$ does not accept a width in %q", media)
				return match
			}
			value = repID
		case "Number":
			value = strconv.FormatInt(number, 10)
		case "Time":
			value = strconv.FormatInt(ticks, 10)
		case "Bandwidth":
			value = strconv.FormatInt(bandwidth, 10)
		default:
			firstErr = timebase.New(timebase.StageParse, "dash-template-unknown",
				"unknown template identifier $%s$ in %q", name, media)
			return match
		}
		if width != "" {
			n, err := strconv.Atoi(width)
			if err != nil || n <= 0 || n > 64 {
				firstErr = timebase.New(timebase.StageParse, "dash-template-format",
					"invalid width %%0%sd in %q", width, media)
				return match
			}
			value = fmt.Sprintf("%0*s", n, value)
		}
		return value
	})
	if firstErr != nil {
		return "", firstErr
	}
	if strings.Contains(out, "$") {
		return "", timebase.New(timebase.StageParse, "dash-template-unclosed",
			"unsubstituted '$' remains in %q", media)
	}
	return out, nil
}
