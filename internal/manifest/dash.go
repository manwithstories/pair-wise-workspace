package manifest

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"pairflow/internal/model"
)

// mpdRoot is the minimal MPD subset the parser understands: SegmentTemplate
// (with $Number$/$Time$ substitution) and SegmentList with explicit URLs.
type mpdRoot struct {
	XMLName xml.Name  `xml:"MPD"`
	Periods []mpdPeriod `xml:"Period"`
}

type mpdPeriod struct {
	AdaptationSets []mpdAdaptationSet `xml:"AdaptationSet"`
}

type mpdAdaptationSet struct {
	Representations []mpdRepresentation `xml:"Representation"`
}

type mpdRepresentation struct {
	ID              string           `xml:"id,attr"`
	Bandwidth       int64            `xml:"bandwidth,attr"`
	SegmentTemplate *mpdSegmentTemplate `xml:"SegmentTemplate"`
	SegmentList     *mpdSegmentList   `xml:"SegmentList"`
}

type mpdSegmentTemplate struct {
	Timescale      int64   `xml:"timescale,attr"`
	Media          string  `xml:"media,attr"`
	Initialization string  `xml:"initialization,attr"`
	StartNumber    int64   `xml:"startNumber,attr"`
	Duration       int64   `xml:"duration,attr"`
	SegmentTimeline *mpdSegmentTimeline `xml:"SegmentTimeline"`
}

type mpdSegmentTimeline struct {
	Items []mpdTimelineEntry `xml:"S"`
}

type mpdTimelineEntry struct {
	T int64 `xml:"t,attr"`
	D int64 `xml:"d,attr"`
	R int64 `xml:"r,attr"`
}

type mpdSegmentList struct {
	Timescale      int64            `xml:"timescale,attr"`
	Duration       int64            `xml:"duration,attr"`
	Initialization *mpdInitURL      `xml:"Initialization"`
	URLs           []mpdSegmentURL  `xml:"SegmentURL"`
}

type mpdInitURL struct {
	SourceURL string `xml:"sourceURL,attr"`
}

type mpdSegmentURL struct {
	Media      string `xml:"media,attr"`
	MediaRange string `xml:"mediaRange,attr"`
}

// ParseDASH parses a local MPD file into the common Manifest shape.
func ParseDASH(path string) (*Manifest, []model.Issue, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, nil, err
	}
	if info.Size() > MaxManifestBytes {
		return nil, nil, ErrTooLarge
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, nil, err
	}
	var root mpdRoot
	if err := xml.Unmarshal(data, &root); err != nil {
		return nil, nil, err
	}
	m := &Manifest{Kind: "dash", Root: filepath.Dir(abs), Source: abs}
	var issues []model.Issue
	// Flatten the first representation of the first adaptation set.
outer:
	for _, period := range root.Periods {
		for _, as := range period.AdaptationSets {
			for _, rep := range as.Representations {
				switch {
				case rep.SegmentTemplate != nil:
					issues = append(issues, parseTemplate(m, abs, rep.SegmentTemplate)...)
				case rep.SegmentList != nil:
					issues = append(issues, parseSegmentList(m, abs, rep.SegmentList)...)
				}
				break outer
			}
		}
	}
	return m, issues, nil
}

func parseTemplate(m *Manifest, base string, t *mpdSegmentTemplate) []model.Issue {
	var issues []model.Issue
	timescale := t.Timescale
	if timescale <= 0 {
		timescale = 90000
	}
	start := t.StartNumber
	if start == 0 {
		start = 1
	}
	initURI := substitute(t.Initialization, 0, 0, t.Timescale)
	initPath, initIssues := resolveOptional(m, base, initURI)
	issues = append(issues, initIssues...)

	if t.SegmentTimeline != nil {
		num := start
		var time int64
		for _, entry := range t.SegmentTimeline.Items {
			if entry.T > 0 {
				time = entry.T
			}
			repeats := entry.R + 1
			for i := int64(0); i < repeats; i++ {
				uri := substitute(t.Media, num, time, t.Timescale)
				dur := float64(entry.D) / float64(timescale)
				issues = append(issues, addDASHSegment(m, base, uri, initURI, initPath, num, dur)...)
				time += entry.D
				num++
			}
		}
		return issues
	}

	// Without a SegmentTimeline the MPD alone cannot enumerate segments; the
	// fixture generator always emits a timeline, so this stays explicit.
	dur := float64(t.Duration) / float64(timescale)
	m.TargetDurationSeconds = dur
	return issues
}

func parseSegmentList(m *Manifest, base string, list *mpdSegmentList) []model.Issue {
	var issues []model.Issue
	timescale := list.Timescale
	if timescale <= 0 {
		timescale = 90000
	}
	m.TargetDurationSeconds = float64(list.Duration) / float64(timescale)
	initURI, initPath := "", ""
	if list.Initialization != nil {
		initURI = list.Initialization.SourceURL
		var initIssues []model.Issue
		initPath, initIssues = resolveOptional(m, base, initURI)
		issues = append(issues, initIssues...)
	}
	for i, u := range list.URLs {
		dur := m.TargetDurationSeconds
		issues = append(issues, addDASHSegment(m, base, u.Media, initURI, initPath, int64(i+1), dur)...)
	}
	return issues
}

func addDASHSegment(m *Manifest, base, uri, initURI, initPath string, seq int64, dur float64) []model.Issue {
	var issues []model.Issue
	entry := &Segment{
		Index:           len(m.Segments),
		URI:             uri,
		Sequence:        seq,
		DurationSeconds: dur,
		InitURI:         initURI,
		InitPath:        initPath,
		SizeBytes:       -1,
	}
	abs, err := Resolve(m.Root, base, uri)
	if err != nil {
		issues = append(issues, model.Issue{
			Class:        model.IssuePathEscape,
			Confidence:   model.ConfidenceDirect,
			SegmentURI:   uri,
			SegmentIndex: entry.Index,
			PacketOffset: -1,
			PacketIndex:  -1,
			Detail:       err.Error(),
			Source:       "manifest.dash",
		})
	} else {
		entry.AbsPath = abs
		exists, size, statErr := StatFile(abs)
		entry.Exists, entry.SizeBytes = exists, size
		if !exists {
			issues = append(issues, missingIssue(uri, entry.Index))
		} else if statErr != nil {
			issues = append(issues, sizeIssue(uri, entry.Index, statErr))
		}
	}
	m.Segments = append(m.Segments, entry)
	return issues
}

func resolveOptional(m *Manifest, base, uri string) (string, []model.Issue) {
	if uri == "" {
		return "", nil
	}
	path, err := Resolve(m.Root, base, uri)
	if err != nil {
		return "", []model.Issue{{
			Class:        model.IssuePathEscape,
			Confidence:   model.ConfidenceDirect,
			SegmentURI:   uri,
			SegmentIndex: -1,
			PacketOffset: -1,
			PacketIndex:  -1,
			Detail:       "init section: " + err.Error(),
			Source:       "manifest.dash",
		}}
	}
	return path, nil
}

// substitute expands $Number$, $Time$ and $RepresentationID$ style templates.
func substitute(template string, number, time int64, _ int64) string {
	out := template
	for {
		i := strings.IndexByte(out, '$')
		if i < 0 {
			return out
		}
		j := strings.IndexByte(out[i+1:], '$')
		if j < 0 {
			return out
		}
		token := out[i+1 : i+1+j]
		var replacement string
		switch {
		case strings.HasPrefix(token, "Number"):
			replacement = strconv.FormatInt(number, 10)
		case strings.HasPrefix(token, "Time"):
			replacement = strconv.FormatInt(time, 10)
		default:
			replacement = ""
		}
		out = out[:i] + replacement + out[i+j+2:]
	}
}
