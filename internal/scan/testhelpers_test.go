package scan

import "github.com/abema/go-mp4"

// mp4Stsz, mp4Stts and mp4Stsc build table structs directly for unit tests
// that need tables without a full file.
func mp4Stsz(count uint32, sizes []uint32) mp4.Stsz {
	return mp4.Stsz{SampleCount: count, EntrySize: sizes}
}

func mp4Stts(counts, deltas []uint32) mp4.Stts {
	s := mp4.Stts{EntryCount: uint32(len(counts))}
	for i := range counts {
		s.Entries = append(s.Entries, mp4.SttsEntry{SampleCount: counts[i], SampleDelta: deltas[i]})
	}
	return s
}

func mp4Stsc(firstChunk, perChunk uint32) mp4.Stsc {
	return mp4.Stsc{
		EntryCount: 1,
		Entries:    []mp4.StscEntry{{FirstChunk: firstChunk, SamplesPerChunk: perChunk, SampleDescriptionIndex: 1}},
	}
}
