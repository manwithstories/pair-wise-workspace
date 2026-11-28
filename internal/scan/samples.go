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

// parseFragments reads moof/traf sample tables, emsg and sidx boxes, then
// extracts per-sample payloads (hashes, AVC NAL summary, text previews).
func (r *Result) parseFragments(f *os.File) error {
	trexByTrack := map[uint32]mp4.Trex{}
	for _, b := range r.Boxes.ByType("trex") {
		var trex mp4.Trex
		if err := UnmarshalBox(f, b, &trex); err != nil {
			return err
		}
		trexByTrack[trex.TrackID] = trex
	}
	fragmented := len(r.Boxes.ByType("mvex")) > 0
	mdats := r.Boxes.ByType("mdat")

	for i, moof := range r.Boxes.ByType("moof") {
		var mdat *Box
		for _, m := range mdats {
			if m.Offset >= moof.End() && (mdat == nil || m.Offset < mdat.Offset) {
				mc := m
				mdat = &mc
			}
		}
		frag := Fragment{ID: i, Offset: moof.Offset, Size: moof.Size, Complete: true}
		if mdat == nil {
			frag.Complete = false
		} else {
			frag.Size = mdat.End() - moof.Offset
			if mdat.End() > r.FileSize {
				frag.Complete = false
			}
		}
		gapRecorded := false
		for _, trafBox := range contained(r.Boxes.All, moof, "traf") {
			samples, trackID, err := expandTraf(f, r.Boxes.All, moof, trafBox, trexByTrack)
			if err != nil {
				return err
			}
			t := r.Track(trackID)
			if t == nil {
				continue
			}
			for _, s := range samples {
				if s.Offset+s.Size > r.FileSize {
					// Truncated mdat tail: record the exact missing byte
					// range once and keep every complete sample.
					if !gapRecorded {
						gapRecorded = true
						length := int64(-1)
						if mdat != nil {
							length = mdat.End() - r.FileSize
						}
						r.Faults.Add(media.FaultMdatTailTruncated, trackID, i,
							r.FileSize, length, "samples lost at truncated mdat tail")
					}
					frag.Complete = false
					continue
				}
				s.Fragment = i
				t.Samples = append(t.Samples, s)
			}
		}
		r.Fragments = append(r.Fragments, frag)
	}

	if err := r.parseEmsg(f); err != nil {
		return err
	}
	if err := r.parseSidx(f); err != nil {
		return err
	}
	for i := range r.Tracks {
		t := &r.Tracks[i]
		if fragmented && t.Handler == "vide" && !t.StssPresent && !t.SidxPresent {
			r.Faults.Add(media.FaultMissingSyncIndex, t.ID, -1, -1, -1,
				"no stss/sidx; sync samples must be rebuilt from sample flags")
		}
	}
	return r.readPayloads(f)
}

// expandTraf expands one traf into sample boundaries using tfhd/tfdt/trun.
func expandTraf(f *os.File, all []Box, moof Box, traf Box, trexByTrack map[uint32]mp4.Trex) ([]media.Sample, uint32, error) {
	var tfhd mp4.Tfhd
	var tfdt *mp4.Tfdt
	var truns []mp4.Trun
	for _, b := range contained(all, traf, "tfhd") {
		if err := UnmarshalBox(f, b, &tfhd); err != nil {
			return nil, 0, err
		}
	}
	for _, b := range contained(all, traf, "tfdt") {
		tfdt = &mp4.Tfdt{}
		if err := UnmarshalBox(f, b, tfdt); err != nil {
			return nil, 0, err
		}
	}
	for _, b := range contained(all, traf, "trun") {
		var tr mp4.Trun
		if err := UnmarshalBox(f, b, &tr); err != nil {
			return nil, 0, err
		}
		truns = append(truns, tr)
	}
	trex := trexByTrack[tfhd.TrackID]
	defDur, defSize, defFlags := tfhd.DefaultSampleDuration, tfhd.DefaultSampleSize, tfhd.DefaultSampleFlags
	if defDur == 0 {
		defDur = trex.DefaultSampleDuration
	}
	if defSize == 0 {
		defSize = trex.DefaultSampleSize
	}
	if defFlags == 0 {
		defFlags = trex.DefaultSampleFlags
	}
	var base int64
	if tfdt != nil {
		if tfdt.Version == 1 {
			base = int64(tfdt.BaseMediaDecodeTimeV1)
		} else {
			base = int64(tfdt.BaseMediaDecodeTimeV0)
		}
	}
	var out []media.Sample
	dts := base
	idx := 0
	for _, tr := range truns {
		pos := moof.Offset + int64(tr.DataOffset)
		for _, e := range tr.Entries {
			dur, size, flags := e.SampleDuration, e.SampleSize, e.SampleFlags
			if dur == 0 {
				dur = defDur
			}
			if size == 0 {
				size = defSize
			}
			if flags == 0 {
				flags = defFlags
			}
			cto := int32(e.SampleCompositionTimeOffsetV0)
			if tr.Version == 1 {
				cto = e.SampleCompositionTimeOffsetV1
			}
			out = append(out, media.Sample{
				Index:    idx,
				DTS:      dts,
				Duration: dur,
				CTO:      cto,
				Sync:     flags&0x00010000 == 0,
				Offset:   pos,
				Size:     int64(size),
			})
			pos += int64(size)
			dts += int64(dur)
			idx++
		}
	}
	return out, tfhd.TrackID, nil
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

// parseEmsg reads stream-level emsg boxes with their exact byte ranges.
func (r *Result) parseEmsg(f *os.File) error {
	for _, b := range r.Boxes.ByType("emsg") {
		var em mp4.Emsg
		if err := UnmarshalBox(f, b, &em); err != nil {
			return err
		}
		e := Emsg{
			Fragment:  -1,
			Offset:    b.Offset,
			Size:      b.Size,
			Version:   em.Version,
			Scheme:    em.SchemeIdUri,
			Value:     em.Value,
			Timescale: em.Timescale,
			Duration:  em.EventDuration,
			ID:        em.Id,
			Message:   string(em.MessageData),
		}
		if em.Version == 1 {
			e.PresentationTime = em.PresentationTime
		} else {
			e.PresentationTime = uint64(em.PresentationTimeDelta)
		}
		for i, moof := range r.Boxes.ByType("moof") {
			if moof.Offset > b.Offset {
				e.Fragment = i
				break
			}
		}
		sum := sha256.Sum256(r.readRange(f, b.Offset, b.Size))
		e.SHA256 = sum
		r.Emsgs = append(r.Emsgs, e)
	}
	return nil
}

// parseSidx reads sidx boxes and records which fragments each track declares
// to start with a SAP.
func (r *Result) parseSidx(f *os.File) error {
	moofs := r.Boxes.ByType("moof")
	for _, b := range r.Boxes.ByType("sidx") {
		var sx mp4.Sidx
		if err := UnmarshalBox(f, b, &sx); err != nil {
			return err
		}
		t := r.Track(sx.ReferenceID)
		if t == nil {
			continue
		}
		t.SidxPresent = true
		pos := b.End()
		if sx.Version == 1 {
			pos += int64(sx.FirstOffsetV1)
		} else {
			pos += int64(sx.FirstOffsetV0)
		}
		for _, ref := range sx.References {
			if ref.StartsWithSAP {
				for i, moof := range moofs {
					if moof.Offset == pos {
						t.SidxSAPs = append(t.SidxSAPs, i)
						break
					}
				}
			}
			pos += int64(ref.ReferencedSize)
		}
	}
	return nil
}

// readRange reads exactly [offset, offset+size) from f.
func (r *Result) readRange(f *os.File, offset, size int64) []byte {
	buf := make([]byte, size)
	if _, err := f.ReadAt(buf, offset); err != nil {
		return nil
	}
	return buf
}

// readPayloads fills per-sample hashes, AVC NAL summaries and text previews.
func (r *Result) readPayloads(f *os.File) error {
	for ti := range r.Tracks {
		t := &r.Tracks[ti]
		for si := range t.Samples {
			s := &t.Samples[si]
			data := r.readRange(f, s.Offset, s.Size)
			if data == nil {
				return io.ErrUnexpectedEOF
			}
			s.SHA256 = sha256.Sum256(data)
			switch t.Handler {
			case "vide":
				s.HasIDR, s.HasSEI, s.Text = scanAVC(data)
			default:
				s.Text = string(data)
			}
		}
	}
	return nil
}

// scanAVC walks AVCC-length-prefixed NAL units, reporting IDR and SEI
// presence and extracting SEI user-data text.
func scanAVC(data []byte) (hasIDR, hasSEI bool, seiText string) {
	for len(data) >= 4 {
		n := int(data[0])<<24 | int(data[1])<<16 | int(data[2])<<8 | int(data[3])
		data = data[4:]
		if n <= 0 || n > len(data) {
			return
		}
		nal := data[:n]
		data = data[n:]
		switch nal[0] & 0x1f {
		case 5:
			hasIDR = true
		case 6:
			hasSEI = true
			if txt := seiUserData(nal[1:]); txt != "" {
				seiText = txt
			}
		}
	}
	return
}

// seiUserData extracts the text of a user_data_unregistered SEI payload
// (payload type 5: 16-byte UUID followed by ASCII text).
func seiUserData(payload []byte) string {
	i := 0
	ptype := 0
	for i < len(payload) {
		ptype += int(payload[i])
		if payload[i] != 0xff {
			i++
			break
		}
		i++
	}
	psize := 0
	for i < len(payload) {
		psize += int(payload[i])
		if payload[i] != 0xff {
			i++
			break
		}
		i++
	}
	if ptype != 5 || i+psize > len(payload) || psize < 16 {
		return ""
	}
	return string(payload[i+16 : i+psize])
}
