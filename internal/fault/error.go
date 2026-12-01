// Package fault defines the structured error model shared by the probe,
// edit, audio and transaction subsystems. Every defect is anchored to a
// byte offset, stream index, source timestamp and processing phase so that
// damage can be located to within one packet.
package fault

import "fmt"

// Phase identifies the pipeline stage that observed the defect.
type Phase string

const (
	PhaseManifest Phase = "manifest"
	PhaseProbe    Phase = "probe"
	PhaseEdit     Phase = "edit"
	PhaseAudio    Phase = "audio"
	PhaseJournal  Phase = "journal"
	PhaseCommit   Phase = "commit"
)

// Kind enumerates the distinguishable media defects.
type Kind string

const (
	KindTruncatedPacket  Kind = "truncated_packet"
	KindCorruptPacket    Kind = "corrupt_packet"
	KindIndexGap         Kind = "index_gap"
	KindIllegalTimestamp Kind = "illegal_timestamp"
	KindJournalChecksum  Kind = "journal_checksum"
	KindDiskWrite        Kind = "disk_write"
	KindUnrecoverable    Kind = "unrecoverable_decoder"
)

// Error carries the full provenance of a defect.
type Error struct {
	Kind        Kind  `json:"kind"`
	Phase       Phase `json:"phase"`
	StreamIndex int   `json:"stream_index"`
	// ByteOffset is the source file byte offset where the defect begins.
	ByteOffset int64 `json:"byte_offset"`
	// LastGoodPts is the most recent confirmable timestamp in stream ticks.
	LastGoodPts int64 `json:"last_good_pts"`
	// TimebaseNum/TimebaseDen interpret LastGoodPts.
	TimebaseNum int64 `json:"timebase_num"`
	TimebaseDen int64 `json:"timebase_den"`
	// PacketIndex is the zero-based packet ordinal near the defect.
	PacketIndex int64  `json:"packet_index"`
	Message     string `json:"message"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("fault[%s] phase=%s stream=%d offset=%d pkt=%d pts=%d (%d/%d): %s",
		e.Kind, e.Phase, e.StreamIndex, e.ByteOffset, e.PacketIndex,
		e.LastGoodPts, e.TimebaseNum, e.TimebaseDen, e.Message)
}

// New builds a fault.Error fluently.
func New(kind Kind, phase Phase, msg string) *Error {
	return &Error{Kind: kind, Phase: phase, Message: msg, StreamIndex: -1,
		ByteOffset: -1, LastGoodPts: -1, PacketIndex: -1}
}

// WithStream attaches the stream ordinal.
func (e *Error) WithStream(i int) *Error { e.StreamIndex = i; return e }

// WithOffset attaches the source byte offset.
func (e *Error) WithOffset(o int64) *Error { e.ByteOffset = o; return e }

// WithPts attaches the last confirmable timestamp and its timebase.
func (e *Error) WithPts(pts, num, den int64) *Error {
	e.LastGoodPts, e.TimebaseNum, e.TimebaseDen = pts, num, den
	return e
}

// WithPacket attaches the packet ordinal.
func (e *Error) WithPacket(i int64) *Error { e.PacketIndex = i; return e }
