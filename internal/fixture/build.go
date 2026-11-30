package fixture

// TrackSpec describes one track emitted by the generator.
type TrackSpec struct {
	ID          uint32
	Handler     string // "vide", "soun", "text" or "meta"
	Timescale   uint32
	SampleCount int
	Delta       uint32 // sample duration in track ticks
	SyncEvery   int    // 1-based keyframe interval; 0 means every sample is sync
	// Payload returns the sample body; sample index is zero-based.
	Payload func(i int) []byte
}

// Duration returns the track duration in its timescale.
func (t TrackSpec) Duration() uint64 { return uint64(t.SampleCount) * uint64(t.Delta) }

func (t TrackSpec) sampleSizes() []uint32 {
	sizes := make([]uint32, t.SampleCount)
	for i := range sizes {
		sizes[i] = uint32(len(t.Payload(i)))
	}
	return sizes
}

// stbl assembles the sample table. chunkBase is the absolute file offset of
// the track's first sample; one chunk per track keeps the table readable.
func (t TrackSpec) stbl(chunkBase uint64) []byte {
	sizes := t.sampleSizes()
	stsd := fullBox("stsd", 0, 0, cat(u32(1), box("mp4v", cat(zeros(6), u16(1), zeros(16), u16(640), u16(360), zeros(4), zeros(4), zeros(4), u16(1)))))
	stts := fullBox("stts", 0, 0, cat(u32(1), u32(uint32(t.SampleCount)), u32(t.Delta)))
	stsc := fullBox("stsc", 0, 0, cat(u32(1), u32(1), u32(uint32(t.SampleCount)), u32(1)))

	stszPayload := cat(u32(0), u32(uint32(len(sizes))))
	for _, s := range sizes {
		stszPayload = append(stszPayload, u32(s)...)
	}
	stsz := fullBox("stsz", 0, 0, stszPayload)
	stco := fullBox("stco", 0, 0, cat(u32(1), u32(uint32(chunkBase))))

	parts := [][]byte{stsd, stts, stsc, stsz, stco}
	if t.SyncEvery > 1 || t.SyncEvery < 0 {
		var entries []byte
		count := 0
		for i := 0; i < t.SampleCount; i++ {
			sync := t.SyncEvery <= 0 || i%t.SyncEvery == 0
			if sync {
				count++
				entries = append(entries, u32(uint32(i+1))...)
			}
		}
		parts = append(parts, fullBox("stss", 0, 0, cat(u32(uint32(count)), entries)))
	}
	return box("stbl", cat(parts...))
}

func (t TrackSpec) trak(chunkBase uint64, movieTimescale uint32) []byte {
	movieDur := uint64(0)
	if movieTimescale > 0 {
		movieDur = t.Duration() * uint64(movieTimescale) / uint64(t.Timescale)
	}
	tkhdPayload := cat(
		u32(0), u32(0), u32(t.ID), u32(0), u32(uint32(movieDur)),
		zeros(8), u16(0), u16(0), u16(0), u16(0), unityMatrix(),
		u32(640<<16), u32(360<<16),
	)
	tkhd := fullBox("tkhd", 0, 0x000003, tkhdPayload)
	mdhd := fullBox("mdhd", 0, 0, cat(
		u32(0), u32(0), u32(t.Timescale), u32(uint32(t.Duration())),
		u16(0x55c4), u16(0), // "und"
	))
	hdlr := fullBox("hdlr", 0, 0, cat(u32(0), []byte(t.Handler), zeros(12), cString("mediascan")))
	dinf := box("dinf", fullBox("dref", 0, 0, cat(u32(1), fullBox("url ", 0, 1, nil))))
	minf := box("minf", cat(hdlr, dinf, t.stbl(chunkBase)))
	mdia := box("mdia", cat(mdhd, hdlr, minf))
	return box("trak", cat(tkhd, mdia))
}

func mdatLayout(tracks []TrackSpec) (data []byte, bases []uint64) {
	bases = make([]uint64, len(tracks))
	for i, t := range tracks {
		bases[i] = uint64(len(data))
		for s := 0; s < t.SampleCount; s++ {
			data = append(data, t.Payload(s)...)
		}
	}
	return data, bases
}

// MP4Options controls Generate.
type MP4Options struct {
	Seed            int64
	MovieTimescale  uint32
	Tracks          []TrackSpec
	ExtraTopLevel   [][]byte // additional top-level boxes (emsg, ...)
	ExtraMovieLevel [][]byte // boxes appended inside moov (udta, ...)
	// TruncateAt, when positive, cuts the finished file to that many bytes.
	TruncateAt int
}

// Generate produces a complete MP4 byte slice. All sample payloads come
// from TrackSpec.Payload, so the caller controls determinism.
func Generate(opts MP4Options) ([]byte, error) {
	if opts.MovieTimescale == 0 {
		opts.MovieTimescale = 1000
	}
	if len(opts.Tracks) == 0 {
		return nil, errNoTracks
	}
	mdatData, bases := mdatLayout(opts.Tracks)

	ftyp := box("ftyp", cat([]byte("isom"), u32(512), []byte("isom"), []byte("iso2"), []byte("mp41")))

	buildMoov := func(payloadBase uint64) []byte {
		movieDur := uint64(0)
		for _, t := range opts.Tracks {
			d := t.Duration() * uint64(opts.MovieTimescale) / uint64(t.Timescale)
			if d > movieDur {
				movieDur = d
			}
		}
		mvhd := fullBox("mvhd", 0, 0, cat(
			u32(0), u32(0), u32(opts.MovieTimescale), u32(uint32(movieDur)),
			u32(0x00010000), u16(0x0100), u16(0),
			zeros(8), unityMatrix(), zeros(24), u32(uint32(len(opts.Tracks)+1)),
		))
		parts := [][]byte{mvhd}
		for i, t := range opts.Tracks {
			parts = append(parts, t.trak(payloadBase+bases[i], opts.MovieTimescale))
		}
		parts = append(parts, opts.ExtraMovieLevel...)
		return box("moov", cat(parts...))
	}

	// The moov length is stable under stco patching (fixed-width entries),
	// so compute it once with zero offsets, then rebuild with real ones.
	// Any extra top-level boxes placed before mdat shift the payload.
	moovLen := len(buildMoov(0))
	extraLen := 0
	for _, extra := range opts.ExtraTopLevel {
		extraLen += len(extra)
	}
	mdatPayloadStart := uint64(len(ftyp) + moovLen + extraLen + 8)
	moov := buildMoov(mdatPayloadStart)

	out := cat(ftyp, moov)
	for _, extra := range opts.ExtraTopLevel {
		out = append(out, extra...)
	}
	out = append(out, box("mdat", mdatData)...)

	if opts.TruncateAt > 0 && opts.TruncateAt < len(out) {
		out = out[:opts.TruncateAt]
	}
	return out, nil
}

type fixtureError string

func (e fixtureError) Error() string { return string(e) }

const errNoTracks fixtureError = "fixture: no tracks supplied"
