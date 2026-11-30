package scan

import (
	"fmt"
	"io"

	"github.com/abema/go-mp4"

	"mediascan/internal/fault"
)

// Track is the parsed sample table of one trak box.
type Track struct {
	ID        uint32
	Handler   string // "vide", "soun", "text", "meta", ...
	Timescale uint32
	Duration  uint64 // mdhd duration in track ticks
	Trak      Box    // the enclosing trak box coordinates

	Samples []Sample
	Sync    []int // 1-based sample numbers marked in stss

	// Pending is set when the sample table was incomplete (for example a
	// truncated file cut it off) but the track header was usable.
	Pending bool
}

// Sample is one decoded sample-table entry with resolved file coordinates.
type Sample struct {
	Number   int    // 1-based, matching stss numbering
	Offset   uint64 // absolute byte offset in the file
	Size     uint32
	Duration uint32 // ticks
	Sync     bool
	// DTS is the decode timestamp in track ticks, accumulated exactly.
	DTS uint64
}

// End returns the absolute end offset of the sample body.
func (s Sample) End() uint64 { return s.Offset + uint64(s.Size) }

// trackBuilder accumulates boxes of one trak while walking the box list.
type trackBuilder struct {
	tkhd, mdhd, hdlr                   *Box
	stts, stsc, stsz, stco, co64, stss *Box
}

func (b *trackBuilder) complete() bool {
	return b.mdhd != nil && b.stts != nil && b.stsz != nil && b.stsc != nil && (b.stco != nil || b.co64 != nil)
}

// parseTracks groups the box list by enclosing trak box and decodes each
// sample table. Boxes outside a trak are ignored. Containment by byte range
// is used rather than depth arithmetic so interleaved moof/traf layouts do
// not cross-assign boxes.
func parseTracks(r io.ReadSeeker, boxes []Box) ([]Track, []fault.Fault) {
	var faults []fault.Fault

	type trakGroup struct {
		trak  Box
		build trackBuilder
	}
	var groups []*trakGroup
	for _, b := range boxes {
		if b.Type == "trak" {
			groups = append(groups, &trakGroup{trak: b})
		}
	}
	if len(groups) == 0 {
		faults = append(faults, fault.New(fault.KindTrack, "no trak box found in moov"))
		return nil, faults
	}

	for _, g := range groups {
		for _, b := range boxes {
			if b.Type == "trak" || b.Offset < g.trak.Offset || b.Offset >= g.trak.End() {
				continue
			}
			grab := func(dst **Box) {
				if *dst == nil {
					cp := b
					*dst = &cp
				}
			}
			switch b.Type {
			case "tkhd":
				grab(&g.build.tkhd)
			case "mdhd":
				grab(&g.build.mdhd)
			case "hdlr":
				grab(&g.build.hdlr)
			case "stts":
				grab(&g.build.stts)
			case "stsc":
				grab(&g.build.stsc)
			case "stsz":
				grab(&g.build.stsz)
			case "stco":
				grab(&g.build.stco)
			case "co64":
				grab(&g.build.co64)
			case "stss":
				grab(&g.build.stss)
			}
		}
	}

	var tracks []Track
	for _, g := range groups {
		tr, fs := decodeTrack(r, g.trak, &g.build)
		faults = append(faults, fs...)
		if tr != nil {
			tracks = append(tracks, *tr)
		}
	}
	return tracks, faults
}

func decodeTrack(r io.ReadSeeker, trak Box, b *trackBuilder) (*Track, []fault.Fault) {
	var faults []fault.Fault
	tr := &Track{Trak: trak}

	if b.mdhd == nil {
		faults = append(faults, fault.New(fault.KindTrack, "trak has no mdhd; timescale unknown").
			At(0, "", fault.ByteRange{Start: trak.Offset, End: trak.End()}).AsError())
		return nil, faults
	}
	var mdhd mp4.Mdhd
	if err := readBoxAt(r, b.mdhd, &mdhd); err != nil {
		faults = append(faults, fault.Wrap(fault.KindStructure, err, "mdhd undecodable").
			At(0, "", fault.ByteRange{Start: b.mdhd.Offset, End: b.mdhd.End()}).AsError())
		return nil, faults
	}
	tr.Timescale = mdhd.Timescale
	tr.Duration = mdhd.GetDuration()

	if b.tkhd != nil {
		var tkhd mp4.Tkhd
		if err := readBoxAt(r, b.tkhd, &tkhd); err == nil {
			tr.ID = tkhd.TrackID
		}
	}
	if b.hdlr != nil {
		var hdlr mp4.Hdlr
		if err := readBoxAt(r, b.hdlr, &hdlr); err == nil {
			tr.Handler = string(hdlr.HandlerType[:])
		}
	}
	if tr.Handler == "" {
		faults = append(faults, fault.New(fault.KindTrack, "trak has no usable hdlr handler type").
			At(tr.ID, "", fault.ByteRange{Start: trak.Offset, End: trak.End()}).AsError())
	}
	if tr.Timescale == 0 {
		faults = append(faults, fault.New(fault.KindTimebase, "mdhd timescale is zero").
			At(tr.ID, tr.Handler, fault.ByteRange{Start: b.mdhd.Offset, End: b.mdhd.End()}).AsError())
		return tr, faults
	}

	if !b.complete() {
		tr.Pending = true
		faults = append(faults, fault.New(fault.KindTrack, "sample table incomplete (missing stts/stsc/stsz/stco/co64)").
			At(tr.ID, tr.Handler, fault.ByteRange{Start: trak.Offset, End: trak.End()}).AsError())
		return tr, faults
	}

	var stts mp4.Stts
	var stsc mp4.Stsc
	var stsz mp4.Stsz
	if err := readBoxAt(r, b.stts, &stts); err != nil {
		faults = append(faults, fault.Wrap(fault.KindStructure, err, "stts undecodable").
			At(tr.ID, tr.Handler, fault.ByteRange{Start: b.stts.Offset, End: b.stts.End()}).AsError())
		return tr, faults
	}
	if err := readBoxAt(r, b.stsc, &stsc); err != nil {
		faults = append(faults, fault.Wrap(fault.KindStructure, err, "stsc undecodable").
			At(tr.ID, tr.Handler, fault.ByteRange{Start: b.stsc.Offset, End: b.stsc.End()}).AsError())
		return tr, faults
	}
	if err := readBoxAt(r, b.stsz, &stsz); err != nil {
		faults = append(faults, fault.Wrap(fault.KindStructure, err, "stsz undecodable").
			At(tr.ID, tr.Handler, fault.ByteRange{Start: b.stsz.Offset, End: b.stsz.End()}).AsError())
		return tr, faults
	}

	var chunkOffsets []uint64
	if b.stco != nil {
		var stco mp4.Stco
		if err := readBoxAt(r, b.stco, &stco); err != nil {
			faults = append(faults, fault.Wrap(fault.KindStructure, err, "stco undecodable").
				At(tr.ID, tr.Handler, fault.ByteRange{Start: b.stco.Offset, End: b.stco.End()}).AsError())
			return tr, faults
		}
		for _, o := range stco.ChunkOffset {
			chunkOffsets = append(chunkOffsets, uint64(o))
		}
	} else {
		var co64 mp4.Co64
		if err := readBoxAt(r, b.co64, &co64); err != nil {
			faults = append(faults, fault.Wrap(fault.KindStructure, err, "co64 undecodable").
				At(tr.ID, tr.Handler, fault.ByteRange{Start: b.co64.Offset, End: b.co64.End()}).AsError())
			return tr, faults
		}
		chunkOffsets = append(chunkOffsets, co64.ChunkOffset...)
	}

	syncSet := map[uint32]bool{}
	if b.stss != nil {
		var stss mp4.Stss
		if err := readBoxAt(r, b.stss, &stss); err != nil {
			faults = append(faults, fault.Wrap(fault.KindStructure, err, "stss undecodable").
				At(tr.ID, tr.Handler, fault.ByteRange{Start: b.stss.Offset, End: b.stss.End()}).AsError())
		} else {
			for _, n := range stss.SampleNumber {
				syncSet[n] = true
				tr.Sync = append(tr.Sync, int(n))
			}
		}
	}

	samples, fs := buildSamples(tr, stsz, stts, stsc, chunkOffsets, syncSet)
	faults = append(faults, fs...)
	tr.Samples = samples
	return tr, faults
}

// buildSamples resolves per-sample offset, size, duration and DTS from the
// sample tables. Sample numbers are 1-based throughout.
func buildSamples(tr *Track, stsz mp4.Stsz, stts mp4.Stts, stsc mp4.Stsc, chunks []uint64, syncSet map[uint32]bool) ([]Sample, []fault.Fault) {
	var faults []fault.Fault
	count := int(stsz.SampleCount)

	sizes := make([]uint32, count)
	for i := 0; i < count; i++ {
		if stsz.SampleSize != 0 {
			sizes[i] = stsz.SampleSize
		} else if i < len(stsz.EntrySize) {
			sizes[i] = stsz.EntrySize[i]
		}
	}

	type rangeDur struct {
		count int
		delta uint32
	}
	var durs []rangeDur
	total := 0
	for _, e := range stts.Entries {
		durs = append(durs, rangeDur{count: int(e.SampleCount), delta: e.SampleDelta})
		total += int(e.SampleCount)
	}
	if total < count {
		faults = append(faults, fault.New(fault.KindStructure,
			fmt.Sprintf("stts covers %d samples but stsz declares %d", total, count)).
			At(tr.ID, tr.Handler, fault.ByteRange{Start: tr.Trak.Offset, End: tr.Trak.End()}).AsError())
		count = total
		sizes = sizes[:count]
	}

	// Flatten stsc into runs of (firstChunk, samplesPerChunk).
	out := make([]Sample, 0, count)
	si := 0
	di := 0
	durLeft := 0
	if len(durs) > 0 {
		durLeft = durs[0].count
	}
	var dts uint64
	for ci, chunkStart := range chunks {
		chunkNo := ci + 1
		spc := samplesForChunk(stsc.Entries, chunkNo)
		if spc == 0 {
			continue
		}
		off := chunkStart
		for k := uint32(0); k < spc && si < count; k++ {
			var delta uint32
			if di < len(durs) {
				delta = durs[di].delta
				durLeft--
				if durLeft == 0 {
					di++
					if di < len(durs) {
						durLeft = durs[di].count
					}
				}
			}
			s := Sample{
				Number:   si + 1,
				Offset:   off,
				Size:     sizes[si],
				Duration: delta,
				Sync:     syncSet[uint32(si+1)] || len(syncSet) == 0,
				DTS:      dts,
			}
			out = append(out, s)
			off += uint64(s.Size)
			dts += uint64(delta)
			si++
		}
	}
	if si < count {
		faults = append(faults, fault.New(fault.KindStructure,
			fmt.Sprintf("chunk offsets cover %d of %d samples", si, count)).
			At(tr.ID, tr.Handler, fault.ByteRange{Start: tr.Trak.Offset, End: tr.Trak.End()}).AsError())
	}
	return out, faults
}

// samplesForChunk resolves stsc entries to a samples-per-chunk count. The
// entry with the largest FirstChunk <= chunkNo wins.
func samplesForChunk(entries []mp4.StscEntry, chunkNo int) uint32 {
	spc := uint32(0)
	for _, e := range entries {
		if int(e.FirstChunk) <= chunkNo {
			spc = e.SamplesPerChunk
		} else {
			break
		}
	}
	return spc
}

// readBoxAt seeks to the box payload and unmarshals it into dst.
func readBoxAt(r io.ReadSeeker, b *Box, dst mp4.IBox) error {
	if _, err := r.Seek(int64(b.PayloadOffset()), io.SeekStart); err != nil {
		return err
	}
	_, err := mp4.Unmarshal(r, b.Size-b.HeaderSize, dst, mp4.Context{})
	return err
}
