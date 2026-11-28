package manifest

import (
	"encoding/xml"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"relayforge/internal/timebase"
)

// DASH parsing. encoding/xml maps the MPD tree; all timing attributes are kept
// as strings until timebase converts them, so a "0" timescale or a malformed
// duration is a structured error rather than a silent default.

type mpdDoc struct {
	XMLName                   xml.Name    `xml:"MPD"`
	Type                      string      `xml:"type,attr"`
	MediaPresentationDuration string      `xml:"mediaPresentationDuration,attr"`
	Periods                   []mpdPeriod `xml:"Period"`
}

type mpdPeriod struct {
	ID             string             `xml:"id,attr"`
	Duration       string             `xml:"duration,attr"`
	BaseURL        string             `xml:"BaseURL"`
	AdaptationSets []mpdAdaptationSet `xml:"AdaptationSet"`
}

type mpdAdaptationSet struct {
	ID              string              `xml:"id,attr"`
	ContentType     string              `xml:"contentType,attr"`
	MimeType        string              `xml:"mimeType,attr"`
	CodecsAttr      string              `xml:"codecs,attr"`
	Lang            string              `xml:"lang,attr"`
	SegmentTemplate *mpdSegmentTemplate `xml:"SegmentTemplate"`
	Representations []mpdRepresentation `xml:"Representation"`
}

type mpdRepresentation struct {
	ID              string              `xml:"id,attr"`
	Bandwidth       int64               `xml:"bandwidth,attr"`
	Codecs          string              `xml:"codecs,attr"`
	MimeType        string              `xml:"mimeType,attr"`
	SegmentTemplate *mpdSegmentTemplate `xml:"SegmentTemplate"`
}

type mpdSegmentTemplate struct {
	Timescale              string       `xml:"timescale,attr"`
	Duration               string       `xml:"duration,attr"`
	PresentationTimeOffset string       `xml:"presentationTimeOffset,attr"`
	Media                  string       `xml:"media,attr"`
	Initialization         string       `xml:"initialization,attr"`
	StartNumber            string       `xml:"startNumber,attr"`
	SegmentTimeline        *mpdTimeline `xml:"SegmentTimeline"`
}

type mpdTimeline struct {
	Entries []mpdS `xml:"S"`
}

type mpdS struct {
	T string `xml:"t,attr"`
	D string `xml:"d,attr"`
	R string `xml:"r,attr"`
}

// merge fills every empty field of child from parent and returns a new value.
func (child mpdSegmentTemplate) merge(parent *mpdSegmentTemplate) mpdSegmentTemplate {
	if parent == nil {
		return child
	}
	if child.Timescale == "" {
		child.Timescale = parent.Timescale
	}
	if child.Duration == "" {
		child.Duration = parent.Duration
	}
	if child.PresentationTimeOffset == "" {
		child.PresentationTimeOffset = parent.PresentationTimeOffset
	}
	if child.Media == "" {
		child.Media = parent.Media
	}
	if child.Initialization == "" {
		child.Initialization = parent.Initialization
	}
	if child.StartNumber == "" {
		child.StartNumber = parent.StartNumber
	}
	if child.SegmentTimeline == nil {
		child.SegmentTimeline = parent.SegmentTimeline
	}
	return child
}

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

func expandTimeline(source, baseDir, repID string, tpl mpdSegmentTemplate, timescale int64,
	pto timebase.Duration, startNumber int64, track string, lim Limits) ([]Segment, error) {
	var segments []Segment
	var cursorTicks int64
	number := startNumber
	seenStart := map[timebase.Instant]int64{}
	for _, s := range tpl.SegmentTimeline.Entries {
		if s.T != "" {
			t, err := strconv.ParseInt(s.T, 10, 64)
			if err != nil || t < 0 {
				return nil, timebase.New(timebase.StageParse, "dash-timeline-t",
					"%s: Representation %q timeline t=%q is invalid", source, repID, s.T).
					WithLocation(track, repID, number)
			}
			cursorTicks = t
		}
		dTicks, err := strconv.ParseInt(s.D, 10, 64)
		if err != nil || dTicks <= 0 {
			return nil, timebase.New(timebase.StageParse, "dash-duration-invalid",
				"%s: Representation %q has non-positive duration d=%q", source, repID, s.D).
				WithLocation(track, repID, number)
		}
		repeat := int64(0)
		if s.R != "" {
			r, err := strconv.ParseInt(s.R, 10, 64)
			if err != nil || r < 0 {
				return nil, timebase.New(timebase.StageParse, "dash-timeline-repeat",
					"%s: Representation %q r=%q is unsupported (only r>=0)", source, repID, s.R).
					WithLocation(track, repID, number)
			}
			repeat = r
		}
		dur, err := timebase.FromTicks(dTicks, timescale)
		if err != nil {
			return nil, enrichFault(err, track, repID, number)
		}
		for k := int64(0); k <= repeat; k++ {
			if len(segments) >= lim.Segments {
				return nil, timebase.New(timebase.StageParse, "dash-segments-limit",
					"%s: Representation %q exceeds %d segments", source, repID, lim.Segments).
					WithLocation(track, repID, number)
			}
			startTicks := cursorTicks
			startNs, err := timebase.FromTicks(startTicks, timescale)
			if err != nil {
				return nil, enrichFault(err, track, repID, number)
			}
			if startNs < pto {
				return nil, timebase.New(timebase.StageParse, "dash-negative-start",
					"%s: Representation %q segment %d starts before presentationTimeOffset", source, repID, number).
					WithLocation(track, repID, number)
			}
			start := timebase.Instant(startNs - pto)
			if prev, dup := seenStart[start]; dup {
				return nil, timebase.New(timebase.StageParse, "dash-seq-duplicate",
					"%s: Representation %q segment %d repeats start %d (previous number %d)",
					source, repID, number, int64(start), prev).WithLocation(track, repID, number)
			}
			seenStart[start] = number
			uri, err := segmentRef(source, baseDir, repID, tpl.Media, number, startTicks, 0)
			if err != nil {
				return nil, enrichFault(err, track, repID, number)
			}
			segments = append(segments, Segment{Number: number, Start: start, Duration: dur, URI: uri})
			number++
			cursorTicks += dTicks
		}
	}
	return segments, nil
}

func expandFixedDuration(source, baseDir, repID string, tpl mpdSegmentTemplate, timescale int64,
	pto timebase.Duration, startNumber int64, track string, periodDuration timebase.Duration, lim Limits) ([]Segment, error) {
	dTicks, err := strconv.ParseInt(tpl.Duration, 10, 64)
	if err != nil || dTicks <= 0 {
		return nil, timebase.New(timebase.StageParse, "dash-duration-invalid",
			"%s: Representation %q has non-positive duration %q", source, repID, tpl.Duration).
			WithLocation(track, repID, 0)
	}
	dur, err := timebase.FromTicks(dTicks, timescale)
	if err != nil {
		return nil, enrichFault(err, track, repID, 0)
	}
	if dur <= 0 {
		return nil, timebase.New(timebase.StageParse, "dash-duration-invalid",
			"%s: Representation %q duration rounds to zero", source, repID).
			WithLocation(track, repID, 0)
	}
	// With a fixed @duration the Period span is covered from its own start;
	// presentationTimeOffset only shifts the media ticks used by $Time$.
	count := int64(periodDuration / dur)
	if periodDuration%dur != 0 {
		count++ // trailing partial segment
	}
	if count == 0 {
		return nil, timebase.New(timebase.StageParse, "dash-empty",
			"%s: Representation %q duration %d ns is shorter than one segment", source, repID, int64(periodDuration)).
			WithLocation(track, repID, startNumber)
	}
	if count > int64(lim.Segments) {
		return nil, timebase.New(timebase.StageParse, "dash-segments-limit",
			"%s: Representation %q would need %d segments, limit %d", source, repID, count, lim.Segments).
			WithLocation(track, repID, startNumber)
	}
	segments := make([]Segment, 0, count)
	for i := int64(0); i < count; i++ {
		number := startNumber + i
		start := timebase.Instant(int64(dur) * i)
		segmentDur := dur
		if remain := periodDuration - timebase.Duration(int64(dur)*i); remain < segmentDur {
			segmentDur = remain
		}
		mediaTicks := nsToTicks(int64(pto)+int64(start), timescale)
		if mediaTicks < 0 {
			return nil, timebase.New(timebase.StageParse, "dash-time-overflow",
				"%s: Representation %q segment %d start overflows ticks", source, repID, number).
				WithLocation(track, repID, number)
		}
		uri, err := segmentRef(source, baseDir, repID, tpl.Media, number, mediaTicks, 0)
		if err != nil {
			return nil, enrichFault(err, track, repID, number)
		}
		segments = append(segments, Segment{Number: number, Start: start, Duration: segmentDur, URI: uri})
	}
	return segments, nil
}

// nsToTicks converts integer nanoseconds back to ticks for the $Time$
// template identifier. The product is guarded; an overflowing start time is
// reported as -1 and rejected by segmentRef's caller.
func nsToTicks(ns, timescale int64) int64 {
	if ns < 0 || (ns != 0 && timescale > (1<<62)/ns) {
		return -1
	}
	return (ns*timescale + 500_000_000) / 1_000_000_000
}
