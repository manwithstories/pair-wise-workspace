package scan

import (
	"io"

	"mediarc/internal/media"
)

// Fragment is one moof+mdat pair, the unit of audit hashing.
type Fragment struct {
	ID       int
	Offset   int64 // moof offset
	Size     int64 // moof..mdat end
	Complete bool  // false when the mdat tail is truncated
}

// Emsg is a parsed emsg box together with its exact byte range.
type Emsg struct {
	Fragment         int // index of the fragment the box precedes
	Offset           int64
	Size             int64
	Version          uint8
	Scheme           string
	Value            string
	Timescale        uint32
	PresentationTime uint64
	Duration         uint32
	ID               uint32
	Message          string
	SHA256           [32]byte
}

// Result is the scanner's complete output: tracks with sample boundaries,
// fragment byte ranges, stream-level emsg boxes and the fault list.
type Result struct {
	File        string
	FileSize    int64
	Fingerprint [32]byte
	Boxes       *Boxes
	Tracks      []media.Track
	Fragments   []Fragment
	Emsgs       []Emsg
	Faults      *media.FaultList
}

// Track returns the track with the given ID, or nil.
func (r *Result) Track(id uint32) *media.Track {
	for i := range r.Tracks {
		if r.Tracks[i].ID == id {
			return &r.Tracks[i]
		}
	}
	return nil
}

// Scan parses the MP4/MOV file at path and returns the full scan result.
// Damaged input never aborts the scan with a panic; defects are recorded in
// Result.Faults and all complete samples are preserved.
func Scan(path string) (*Result, error) {
	fl := media.NewFaultList()
	res := &Result{File: path, Faults: fl}
	// TODO: fingerprint, box walk, moov/moof sample tables, emsg, fragments.
	_ = io.EOF
	return res, nil
}
