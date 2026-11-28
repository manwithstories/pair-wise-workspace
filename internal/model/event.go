package model

// Kind identifies the source format of a metadata event.
type Kind uint8

const (
	KindCue Kind = iota + 1
	KindChapter
	KindID3
	KindEmsg
	KindSEI
)

func (k Kind) String() string {
	switch k {
	case KindCue:
		return "cue"
	case KindChapter:
		return "chapter"
	case KindID3:
		return "id3"
	case KindEmsg:
		return "emsg"
	case KindSEI:
		return "sei"
	}
	return "unknown"
}

// Record is one metadata record exactly as located in a source file, before
// calibration.
type Record struct {
	TrackID      int
	Kind         Kind
	Seq          int64
	SourceOffset int64 // absolute byte offset of the record start
	SourceEnd    int64 // absolute byte offset just past the record
	SourceNs     int64 // uncalibrated time on the source clock
	DurationNs   int64
	Summary      string
}

// Event is a record after calibration onto the program timeline, carrying the
// provenance needed to trace it back to its source bytes.
type Event struct {
	Record
	TimeNs       int64
	CorrectionNs int64
	AnchorSeg    int
	SourceDigest [32]byte
}

// MemBytes is the accounted in-flight cost of an event, used by the pipeline's
// memory budget.
func (e Event) MemBytes() int64 { return 192 + int64(len(e.Summary)) }

// Key identifies an event's source bytes for idempotent replay.
type Key struct {
	TrackID int
	Offset  int64
}

// Key returns the idempotency key of the event.
func (e Event) Key() Key { return Key{TrackID: e.TrackID, Offset: e.SourceOffset} }
