// Package errrec defines the single error record shared by every stage of
// the pipeline: parser, clock fitting, segmentation, repackaging and HLS
// manifest generation. A record always carries the subsystem that produced it,
// the track and block it refers to (when known), the source byte offset and a
// stable category string. Keeping one shape means the terminal report and the
// JSON summary can point at a concrete damaged offset no matter which stage
// first noticed the problem.
package errrec

import (
	"fmt"
	"sort"
)

// Record is one diagnostic emitted while processing a single media input.
type Record struct {
	// Source identifies the media file, normally the camera name.
	Source string `json:"source"`
	// Subsystem is one of "ebml", "index", "clock", "segment", "engine", "hls".
	Subsystem string `json:"subsystem"`
	// Category is a stable machine-readable code, e.g. "truncated_element".
	Category string `json:"category"`
	// Track is the Matroska track number, or 0 when the record is container
	// level and does not belong to a single track.
	Track uint64 `json:"track,omitempty"`
	// Block is the zero-based index of the offending block within its track,
	// or -1 when not applicable.
	Block int64 `json:"block"`
	// Offset is the byte offset in the source file where the problem was
	// detected. -1 means unknown.
	Offset int64 `json:"offset"`
	// Detail is a short human readable explanation.
	Detail string `json:"detail,omitempty"`
	// Fatal marks records that make a safe recovery impossible.
	Fatal bool `json:"fatal,omitempty"`
}

// String renders one line suitable for terminal output. It always includes the
// offending byte offset, even when it is unknown, so damage can be located.
func (r Record) String() string {
	return fmt.Sprintf("%s/%s source=%s track=%d block=%d offset=%d fatal=%t: %s",
		r.Subsystem, r.Category, r.Source, r.Track, r.Block, r.Offset, r.Fatal, r.Detail)
}

// Category constants shared across subsystems. Values are part of the JSON
// contract and must not be renamed casually.
const (
	CatTruncatedElement = "truncated_element" // declared EBML size runs past EOF
	CatUnknownSize      = "unknown_size"      // unknown-size element in a context we cannot bound
	CatBadElementID     = "bad_element_id"    // element ID has an invalid VINT prefix
	CatBadSize          = "bad_size"          // size VINT is malformed or exceeds the limit
	CatResync           = "resync"            // parser skipped garbage to the next valid cluster
	CatBadBlock         = "bad_block"         // block header could not be decoded
	CatOutOfOrder       = "out_of_order"      // block timestamp went backwards without a wrap
	CatWrap             = "clock_wrap"        // device tick counter wrapped
	CatDriftOutlier     = "anchor_outlier"    // sync anchor rejected as an outlier
	CatAnchorGap        = "anchor_gap"        // too few anchors, interval left uncertain
	CatNoMetadata       = "missing_metadata"  // required track or timecode metadata absent
	CatDiscontinuity    = "discontinuity"     // cut position differs from the common grid
	CatGap              = "gap"               // missing media content kept as a hole
	CatFFmpeg           = "ffmpeg_failure"    // external process failed
	CatPathEscape       = "path_escape"       // output path escaped the output root
	CatLimit            = "limit_exceeded"    // configured bound would be exceeded
	CatStaleIndex       = "stale_index"       // index cache fingerprint mismatched
	CatUnrecoverable    = "unrecoverable"     // cannot continue safely at all
)

// List is a collection of records with helpers for summarisation.
type List []Record

// Add appends a record with the given fields.
func (l *List) Add(subsystem, category, source string, track uint64, block, offset int64, detail string) Record {
	r := Record{
		Source:    source,
		Subsystem: subsystem,
		Category:  category,
		Track:     track,
		Block:     block,
		Offset:    offset,
		Detail:    detail,
	}
	*l = append(*l, r)
	return r
}

// Fatal reports whether any record is fatal.
func (l List) Fatal() bool {
	for _, r := range l {
		if r.Fatal {
			return true
		}
	}
	return false
}

// Count returns how many records carry the given category, ignoring subsystem.
func (l List) Count(category string) int {
	n := 0
	for _, r := range l {
		if r.Category == category {
			n++
		}
	}
	return n
}

// WithCategory returns records in the given subsystem and category.
func (l List) WithCategory(subsystem, category string) List {
	var out List
	for _, r := range l {
		if r.Subsystem == subsystem && r.Category == category {
			out = append(out, r)
		}
	}
	return out
}

// Sorted returns a copy ordered by source, subsystem, offset and block so that
// repeated runs report the same sequence.
func (l List) Sorted() List {
	out := append(List(nil), l...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		if a.Subsystem != b.Subsystem {
			return a.Subsystem < b.Subsystem
		}
		if a.Offset != b.Offset {
			return a.Offset < b.Offset
		}
		return a.Block < b.Block
	})
	return out
}
