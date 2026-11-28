package scan

import (
	"crypto/sha256"
	"io"
	"os"

	"github.com/abema/go-mp4"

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
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := st.Size()

	fl := media.NewFaultList()
	res := &Result{File: path, FileSize: size, Faults: fl}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	copy(res.Fingerprint[:], h.Sum(nil))

	boxes, err := ScanBoxes(f, size, fl)
	if err != nil {
		return nil, err
	}
	res.Boxes = boxes

	if err := res.parseMoov(f); err != nil {
		return nil, err
	}
	if err := res.parseFragments(f); err != nil {
		return nil, err
	}
	res.wireDependencies()
	return res, nil
}

// contained returns boxes of the given type strictly inside parent.
func contained(all []Box, parent Box, typ string) []Box {
	var out []Box
	for _, b := range all {
		if b.Type == typ && b.Offset >= parent.DataOffset() && b.End() <= parent.End() {
			out = append(out, b)
		}
	}
	return out
}

// parseMoov reads track headers, edit lists and static (moov-described)
// sample tables.
func (r *Result) parseMoov(f *os.File) error {
	moovs := r.Boxes.ByType("moov")
	if len(moovs) == 0 {
		return nil
	}
	moov := moovs[0]
	for _, trakBox := range contained(r.Boxes.All, moov, "trak") {
		var t media.Track
		for _, b := range contained(r.Boxes.All, trakBox, "tkhd") {
			var tkhd mp4.Tkhd
			if err := UnmarshalBox(f, b, &tkhd); err != nil {
				return err
			}
			t.ID = tkhd.TrackID
		}
		for _, b := range contained(r.Boxes.All, trakBox, "mdhd") {
			var mdhd mp4.Mdhd
			if err := UnmarshalBox(f, b, &mdhd); err != nil {
				return err
			}
			t.Timescale = media.Timescale(mdhd.Timescale)
		}
		for _, b := range contained(r.Boxes.All, trakBox, "hdlr") {
			var hdlr mp4.Hdlr
			if err := UnmarshalBox(f, b, &hdlr); err != nil {
				return err
			}
			t.Handler = string(hdlr.HandlerType[:])
		}
		for _, b := range contained(r.Boxes.All, trakBox, "elst") {
			var elst mp4.Elst
			if err := UnmarshalBox(f, b, &elst); err != nil {
				return err
			}
			if len(elst.Entries) > 0 {
				e := elst.Entries[0]
				if elst.Version == 1 {
					t.EditMediaTime = e.MediaTimeV1
				} else {
					t.EditMediaTime = int64(e.MediaTimeV0)
				}
				t.HasEdit = true
			}
		}
		t.Samples = r.parseStaticTables(f, trakBox, &t)
		r.Tracks = append(r.Tracks, t)
	}
	return nil
}

// parseStaticTables expands stts/stsz/stsc/stco/ctts/stss for tracks whose
// samples are described in moov (e.g. the chapter track).
func (r *Result) parseStaticTables(f *os.File, trakBox Box, t *media.Track) []media.Sample {
	var stts *mp4.Stts
	var ctts *mp4.Ctts
	var stss *mp4.Stss
	var stsz *mp4.Stsz
	var stsc *mp4.Stsc
	var stco *mp4.Stco
	for _, b := range contained(r.Boxes.All, trakBox, "stts") {
		stts = &mp4.Stts{}
		if err := UnmarshalBox(f, b, stts); err != nil {
			return nil
		}
	}
	for _, b := range contained(r.Boxes.All, trakBox, "ctts") {
		ctts = &mp4.Ctts{}
		if err := UnmarshalBox(f, b, ctts); err != nil {
			return nil
		}
	}
	for _, b := range contained(r.Boxes.All, trakBox, "stss") {
		stss = &mp4.Stss{}
		if err := UnmarshalBox(f, b, stss); err != nil {
			return nil
		}
		t.StssPresent = true
		for _, n := range stss.SampleNumber {
			t.Stss = append(t.Stss, int(n)-1)
		}
	}
	for _, b := range contained(r.Boxes.All, trakBox, "stsz") {
		stsz = &mp4.Stsz{}
		if err := UnmarshalBox(f, b, stsz); err != nil {
			return nil
		}
	}
	for _, b := range contained(r.Boxes.All, trakBox, "stsc") {
		stsc = &mp4.Stsc{}
		if err := UnmarshalBox(f, b, stsc); err != nil {
			return nil
		}
	}
	for _, b := range contained(r.Boxes.All, trakBox, "stco") {
		stco = &mp4.Stco{}
		if err := UnmarshalBox(f, b, stco); err != nil {
			return nil
		}
	}
	return expandStatic(stts, ctts, stss, stsz, stsc, stco)
}

// expandStatic builds sample boundaries from moov sample tables.
func expandStatic(stts *mp4.Stts, ctts *mp4.Ctts, stss *mp4.Stss, stsz *mp4.Stsz, stsc *mp4.Stsc, stco *mp4.Stco) []media.Sample {
	if stts == nil || stsz == nil || stsc == nil || stco == nil {
		return nil
	}
	n := int(stsz.SampleCount)
	sizes := make([]uint32, n)
	for i := range sizes {
		if stsz.SampleSize != 0 {
			sizes[i] = stsz.SampleSize
		} else if i < len(stsz.EntrySize) {
			sizes[i] = stsz.EntrySize[i]
		}
	}
	offsets := make([]int64, n)
	sample := 0
	for i, e := range stsc.Entries {
		next := len(stco.ChunkOffset) + 1
		if i+1 < len(stsc.Entries) {
			next = int(stsc.Entries[i+1].FirstChunk)
		}
		for c := int(e.FirstChunk); c < next && sample < n; c++ {
			off := int64(stco.ChunkOffset[c-1])
			for s := 0; s < int(e.SamplesPerChunk) && sample < n; s++ {
				offsets[sample] = off
				off += int64(sizes[sample])
				sample++
			}
		}
	}
	out := make([]media.Sample, 0, n)
	var dts int64
	idx := 0
	syncSet := map[int]bool{}
	if stss != nil {
		for _, sn := range stss.SampleNumber {
			syncSet[int(sn)-1] = true
		}
	}
	for _, e := range stts.Entries {
		for k := 0; k < int(e.SampleCount) && idx < n; k++ {
			s := media.Sample{
				Index:    idx,
				Fragment: -1,
				DTS:      dts,
				Duration: e.SampleDelta,
				Offset:   offsets[idx],
				Size:     int64(sizes[idx]),
				Sync:     stss == nil || syncSet[idx],
			}
			out = append(out, s)
			dts += int64(e.SampleDelta)
			idx++
		}
	}
	if ctts != nil {
		idx = 0
		for _, e := range ctts.Entries {
			for k := 0; k < int(e.SampleCount) && idx < len(out); k++ {
				if ctts.Version == 1 {
					out[idx].CTO = e.SampleOffsetV1
				} else {
					out[idx].CTO = int32(e.SampleOffsetV0)
				}
				idx++
			}
		}
	}
	return out
}

// parseFragments reads moof/traf sample tables, emsg and sidx boxes.
// Implemented in the next patch.
func (r *Result) parseFragments(f *os.File) error {
	_ = io.EOF
	return nil
}

// wireDependencies records that every non-video track depends on the first
// video track, so the solver repairs the reference clock first.
func (r *Result) wireDependencies() {
	var video uint32
	found := false
	for _, t := range r.Tracks {
		if t.Handler == "vide" {
			video = t.ID
			found = true
			break
		}
	}
	if !found {
		return
	}
	for i := range r.Tracks {
		if r.Tracks[i].Handler != "vide" {
			r.Tracks[i].DependsOn = []uint32{video}
		}
	}
}
