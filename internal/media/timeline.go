package media

// EventKind enumerates the cross-track timed metadata classes recovered by
// the pipeline: subtitle cues, chapters, ID3 timed metadata, emsg boxes and
// AVC SEI messages.
type EventKind int

const (
	EventSubtitle EventKind = iota
	EventChapter
	EventID3
	EventEmsg
	EventSEI
)

func (k EventKind) String() string {
	switch k {
	case EventSubtitle:
		return "subtitle"
	case EventChapter:
		return "chapter"
	case EventID3:
		return "id3"
	case EventEmsg:
		return "emsg"
	case EventSEI:
		return "sei"
	default:
		return "unknown"
	}
}

// SampleRef pins an event or keyframe to exact source bytes, so every
// repaired item stays traceable to the original media.
type SampleRef struct {
	TrackID  uint32
	Fragment int // fragment index, or -1 for moov-described samples
	Index    int // sample index inside the track, or -1 for box-level items
	Offset   int64
	Size     int64
	SHA256   [32]byte
}

// Event is one timed metadata item. When Located is false the event is
// listed but carries no timestamp: the solver marks ambiguous items instead
// of fabricating a time.
type Event struct {
	ID       string
	Kind     EventKind
	TrackID  uint32
	Tick     Ticks // on GlobalScale; meaningful only when Located
	Duration Ticks // on GlobalScale
	Located  bool
	Label    string
	Sample   SampleRef
}

// Keyframe is a verified random-access point on the global clock.
type Keyframe struct {
	Tick   Ticks
	Sample SampleRef
}

// Sample is one media sample boundary reported by the scanner. DTS, CTO and
// Duration are in the track's own timescale.
type Sample struct {
	Index    int
	Fragment int // fragment index, or -1 for moov-described samples
	DTS      int64
	Duration uint32
	CTO      int32
	Sync     bool
	Offset   int64
	Size     int64
	SHA256   [32]byte
	HasIDR   bool   // AVC: an IDR slice NAL is present
	HasSEI   bool   // AVC: an SEI NAL is present
	Text     string // payload preview: cue text, ID3 body or SEI user data
}

// Track is the scanner's view of one track.
type Track struct {
	ID        uint32
	Handler   string // "vide", "sbtl", "meta", "text"
	Timescale Timescale
	DependsOn []uint32
	Samples   []Sample

	// Edit list: a single media-time offset subtracted during repair.
	HasEdit       bool
	EditMediaTime int64

	// Sync-index sources observed by the scanner.
	StssPresent bool
	SidxPresent bool
	Stss        []int // sync sample indices from stss, when present
	SidxSAPs    []int // fragment indices declared SAP by sidx, when present
}

// Timeline is the shared repaired state consumed by the indexer.
type Timeline struct {
	Tracks    []Track
	Events    []Event
	Keyframes []Keyframe
	Faults    *FaultList
}
