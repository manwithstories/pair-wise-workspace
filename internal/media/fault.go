package media

import "fmt"

// FaultCode is a stable error number identifying a defect class. The same
// code is carried by a gap as it propagates through scan, repair and index
// stages, so a defect is traceable end to end.
type FaultCode int

const (
	FaultBoxHeaderTruncated FaultCode = 1001 + iota // box header cut short
	FaultBoxSizeOverflow                            // declared box size overflows int64
	FaultBoxOutOfRange                              // box extends beyond the file
	FaultMdatTailTruncated                          // samples lost at a truncated mdat tail
	FaultMissingSyncIndex                           // neither stss nor sidx present
	FaultEmsgOutOfRange                             // emsg presentation time outside the movie
	FaultTimescaleOverflow                          // integer timescale conversion overflow
	FaultAmbiguousTime                              // timing cannot be uniquely determined
	FaultGraphCycle                                 // track dependency cycle
	FaultKeyframeConflict                           // sync flags disagree with AVC IDR
)

func (c FaultCode) String() string { return fmt.Sprintf("F%d", int(c)) }

// GapState tells whether the repair solver healed a defect.
type GapState int

const (
	GapOpen GapState = iota
	GapRecovered
	GapUnresolved
)

func (s GapState) String() string {
	switch s {
	case GapRecovered:
		return "recovered"
	case GapUnresolved:
		return "unresolved"
	default:
		return "open"
	}
}

// Gap is one defect interval. ID is assigned once, in first-seen order, and
// is never renumbered as the gap propagates between stages.
type Gap struct {
	ID       string
	Code     FaultCode
	TrackID  uint32
	Fragment int   // fragment index, or -1 when not fragment-scoped
	Offset   int64 // source byte offset where the gap begins, or -1
	Length   int64 // missing bytes, or -1 when unknown
	Detail   string
	State    GapState
}

// FaultList collects gaps in deterministic first-seen order.
type FaultList struct{ gaps []Gap }

func NewFaultList() *FaultList { return &FaultList{} }

// Add appends a gap in the open state and returns its index.
func (f *FaultList) Add(code FaultCode, trackID uint32, fragment int, offset, length int64, detail string) int {
	f.gaps = append(f.gaps, Gap{
		ID:       fmt.Sprintf("G%03d", len(f.gaps)+1),
		Code:     code,
		TrackID:  trackID,
		Fragment: fragment,
		Offset:   offset,
		Length:   length,
		Detail:   detail,
		State:    GapOpen,
	})
	return len(f.gaps) - 1
}

// SetState transitions a gap, e.g. open -> recovered once the solver heals it.
func (f *FaultList) SetState(idx int, s GapState) { f.gaps[idx].State = s }

// All returns a copy of the gaps in first-seen order.
func (f *FaultList) All() []Gap { return append([]Gap(nil), f.gaps...) }

// Count returns how many gaps are in the given state.
func (f *FaultList) Count(s GapState) int {
	n := 0
	for _, g := range f.gaps {
		if g.State == s {
			n++
		}
	}
	return n
}

// Total returns the number of recorded gaps.
func (f *FaultList) Total() int { return len(f.gaps) }
