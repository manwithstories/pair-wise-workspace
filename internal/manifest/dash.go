package manifest

import (
	"encoding/xml"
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
	Width           int                 `xml:"width,attr"`
	Height          int                 `xml:"height,attr"`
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
