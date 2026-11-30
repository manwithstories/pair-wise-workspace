// Package model defines the issue and evidence types shared by the manifest
// parser, transport scanner, index store and runner.
package model

// IssueClass is the stable classification of a detected problem. Values are
// part of the on-disk index format and must not be renumbered.
type IssueClass string

const (
	// IssueNone means no problem was recorded for the subject.
	IssueNone IssueClass = ""

	// IssueTimestampBackwards: PTS/DTS moved backwards without a 33-bit wrap.
	IssueTimestampBackwards IssueClass = "timestamp_backwards"

	// IssueNoKeyframe: a segment contains no random-access keyframe.
	IssueNoKeyframe IssueClass = "no_keyframe"

	// IssueTruncatedPacket: a TS packet is shorter than 188 bytes or its
	// payload does not match its advertised length.
	IssueTruncatedPacket IssueClass = "truncated_packet"

	// IssueMissingSegment: the manifest references a segment file that is
	// absent or outside the allowed path scope.
	IssueMissingSegment IssueClass = "missing_segment"

	// IssueDurationMismatch: measured segment duration disagrees with the
	// manifest declaration beyond the tolerance.
	IssueDurationMismatch IssueClass = "duration_mismatch"

	// IssueContinuity: the TS continuity_counter did not advance as required.
	IssueContinuity IssueClass = "continuity_counter"

	// IssueBadSync: a TS sync byte (0x47) was missing.
	IssueBadSync IssueClass = "bad_sync_byte"

	// IssuePathEscape: a manifest URI escapes the root directory or traverses
	// a symlink that points outside it.
	IssuePathEscape IssueClass = "path_escape"

	// IssueManifestUnreadable: the manifest itself could not be parsed.
	IssueManifestUnreadable IssueClass = "manifest_unreadable"

	// IssuePropagated: damage inferred on a neighbouring segment from an
	// established corruption boundary rather than direct evidence.
	IssuePropagated IssueClass = "propagated_damage"
)

// Confidence states how directly an issue was observed.
type Confidence string

const (
	// ConfidenceDirect: evidence came from bytes inside the subject itself.
	ConfidenceDirect Confidence = "direct"
	// ConfidenceInferred: derived from an adjacent corruption boundary.
	ConfidenceInferred Confidence = "inferred"
)

// Issue is one classified finding attached to a manifest, segment or packet.
type Issue struct {
	// Class is the stable problem category.
	Class IssueClass `json:"class"`
	// Confidence distinguishes direct evidence from boundary propagation.
	Confidence Confidence `json:"confidence"`
	// SegmentURI is the manifest-relative URI of the affected segment.
	SegmentURI string `json:"segment_uri,omitempty"`
	// SegmentIndex is the zero-based position of the segment in the manifest.
	SegmentIndex int `json:"segment_index"`
	// PacketOffset is the byte offset of the first bad TS packet inside the
	// segment file. -1 when not packet-level.
	PacketOffset int64 `json:"packet_offset"`
	// PacketIndex is the zero-based TS packet index, -1 when not packet-level.
	PacketIndex int `json:"packet_index"`
	// TimelineMillis is the position on the shared 90 kHz timeline, rendered
	// in milliseconds for display.
	TimelineMillis int64 `json:"timeline_ms,omitempty"`
	// Detail carries a short human-readable explanation.
	Detail string `json:"detail,omitempty"`
	// Source records the subsystem that produced the issue.
	Source string `json:"source,omitempty"`
}

// FirstBadPacket pinpoints the first corrupted TS packet of a whole stream.
type FirstBadPacket struct {
	SegmentURI   string `json:"segment_uri"`
	SegmentIndex int    `json:"segment_index"`
	PacketOffset int64  `json:"packet_offset"`
	PacketIndex  int    `json:"packet_index"`
	Class        IssueClass `json:"class"`
}

// SegmentState is the lifecycle status of one segment inside the index.
type SegmentState string

const (
	// StatePending: discovered but not yet processed by the runner.
	StatePending SegmentState = "pending"
	// StateScanned: probe evidence has been collected.
	StateScanned SegmentState = "scanned"
	// StateDone: the runner has produced and checksummed its output.
	StateDone SegmentState = "done"
	// StateFailed: processing failed; it must never be mistaken for done.
	StateFailed SegmentState = "failed"
	// StateMissing: the referenced file does not exist.
	StateMissing SegmentState = "missing"
)
