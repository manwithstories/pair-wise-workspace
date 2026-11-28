package media

import "fmt"

// Origin identifies where a metadata value came from. Precedence rules
// (highest first) are: track declaration > container declaration > inferred.
type Origin string

const (
	OriginTrack     Origin = "track"
	OriginContainer Origin = "container"
	OriginInferred  Origin = "inferred"
)

// Precedence returns the numeric precedence of an origin; higher wins.
func (o Origin) Precedence() int {
	switch o {
	case OriginTrack:
		return 3
	case OriginContainer:
		return 2
	case OriginInferred:
		return 1
	}
	return 0
}

// Scalar is one metadata candidate together with its provenance.
type Scalar[T comparable] struct {
	Value  T      `json:"value"`
	Origin Origin `json:"origin"`
}

// Conflict records every competing candidate for one normalized field so
// that the losing declarations remain auditable after adjudication.
type Conflict[T comparable] struct {
	Field      string       `json:"field"`
	Winner     Scalar[T]    `json:"winner"`
	Candidates []Scalar[T]  `json:"candidates"`
}

// Crop is a presentation crop in source pixels.
type Crop struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// String makes crops readable in logs and test failures.
func (c Crop) String() string {
	return fmt.Sprintf("crop(x=%d,y=%d,w=%d,h=%d)", c.X, c.Y, c.Width, c.Height)
}

// ColorDesc is the resolved color description of a video track.
type ColorDesc struct {
	Primaries  string `json:"primaries"`
	Transfer   string `json:"transfer"`
	Space      string `json:"space"`
	Range      string `json:"range"`
}

// TrackMeta models one demuxed track (stream) with all conflicting
// declarations kept separately per origin before normalization.
type TrackMeta struct {
	Index      int             `json:"index"`
	MediaType  string          `json:"media_type"` // "video" | "audio"
	Codec      string          `json:"codec"`
	TimeBase   Rational        `json:"time_base"`
	DurationUs int64           `json:"duration_us"`
	Width      int             `json:"width,omitempty"`
	Height     int             `json:"height,omitempty"`
	SampleRate int             `json:"sample_rate,omitempty"`
	Channels   int             `json:"channels,omitempty"`
	// Per-origin candidate declarations; nil means "not declared there".
	Rotation    []Scalar[int]    `json:"rotation_candidates,omitempty"`
	Crop        []Scalar[Crop]   `json:"crop_candidates,omitempty"`
	Color       []Scalar[ColorDesc] `json:"color_candidates,omitempty"`
}

// Normalization is the adjudicated presentation metadata. Conflicts retains
// the full candidate trail for every field with more than one distinct value.
type Normalization struct {
	TrackIndex int              `json:"track_index"`
	Rotation   int              `json:"rotation_degrees"`
	Crop       Crop             `json:"crop"`
	Color      ColorDesc        `json:"color"`
	Width      int              `json:"presentation_width"`
	Height     int              `json:"presentation_height"`
	Conflicts  []ConflictRecord `json:"conflicts,omitempty"`
}

// ConflictRecord is the origin-agnostic serialization of one conflict.
type ConflictRecord struct {
	Field    string `json:"field"`
	Winner   string `json:"winner_origin"`
	Losers   string `json:"losing_origins"`
}

// Segment is a planned cut on the normalized presentation timeline.
type Segment struct {
	ID         string    `json:"id"`
	Source     string    `json:"source"`
	TrackIndex int       `json:"track_index"`
	Range      TimeRange `json:"range"`
	// Fingerprint is filled by the analysis stage; empty until then.
	Fingerprint string `json:"fingerprint,omitempty"`
	// DuplicateOf points at the first segment sharing content, if any.
	DuplicateOf string `json:"duplicate_of,omitempty"`
	Silence     *SilenceSpan `json:"silence,omitempty"`
}

// SilenceSpan marks a fully silent interval contained in a segment.
type SilenceSpan struct {
	StartUs int64 `json:"start_us"`
	EndUs   int64 `json:"end_us"`
}

// SourceDigest binds every derived artifact to the exact input bytes and
// normalization parameters it was computed from.
type SourceDigest struct {
	Path           string `json:"path"`
	SHA256         string `json:"sha256"`
	Size           int64  `json:"size"`
	NormalizationKey string `json:"normalization_key"`
}

// ReportLine is one deterministic manifest entry per committed segment.
type ReportLine struct {
	SegmentID   string       `json:"segment_id"`
	Source      string       `json:"source"`
	Track       int          `json:"track"`
	StartUs     int64        `json:"start_us"`
	EndUs       int64        `json:"end_us"`
	Fingerprint string       `json:"fingerprint"`
	DuplicateOf string       `json:"duplicate_of,omitempty"`
	SourceSHA   string       `json:"source_sha256"`
	Silence     *SilenceSpan `json:"silence,omitempty"`
}

// Manifest is the final, deterministically ordered output document.
type Manifest struct {
	SchemaVersion int          `json:"schema_version"`
	Seed          int64        `json:"seed"`
	TimeBaseUs    int64        `json:"time_base_us"`
	Sources       []SourceDigest `json:"sources"`
	Segments      []ReportLine `json:"segments"`
	Committed     int          `json:"committed"`
	Skipped       int          `json:"skipped_corrupt"`
}
