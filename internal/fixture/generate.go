// Package fixture generates deterministic MP4/MOV sample media: a clean
// profile and a damaged profile (truncated mdat tail, missing sidx). All
// damage is derived from a fixed seed, never from external material.
package fixture

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"

	"github.com/abema/go-mp4"
)

// Layout constants. Counts are seed-independent so acceptance metrics are
// stable for any seed.
const (
	FragCount     = 8     // moof+mdat pairs
	VideoPerFrag  = 30    // video samples per fragment
	SubPerFrag    = 40    // subtitle cues per fragment
	ID3PerFrag    = 25    // ID3 samples per fragment
	EmsgPerFrag   = 25    // emsg boxes per fragment
	ChapterTotal  = 40    // chapter cues, static track in moov
	SyncEvery     = 15    // video sync sample interval
	VideoScale    = 90000 // video timescale
	VideoDur      = 3000  // video sample duration (30fps)
	TextScale     = 1000  // subtitle/meta/chapter timescale
	SubDur        = 25    // subtitle cue duration
	ID3Dur        = 40    // ID3 sample duration
	ChapterDur    = 200   // chapter duration
	EmsgDur       = 3600  // emsg duration (40ms at 90kHz)
	MetaEditShift = 50    // meta track edit-list media_time
	DamagedKeep   = 14    // video samples kept in the truncated fragment
)

// Track IDs.
const (
	TrackVideo    = 1
	TrackSubtitle = 2
	TrackMeta     = 3
	TrackChapter  = 4
)

// Spec selects what to generate and where.
type Spec struct {
	Seed    int64
	Profile string // "clean" or "damaged"
	Dir     string // output directory for this profile
}

// FragEntry is the manifest record for one fragment.
type FragEntry struct {
	ID       int    `json:"id"`
	Offset   int64  `json:"offset"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256,omitempty"`
	Complete bool   `json:"complete"`
}

// Expected holds the acceptance metrics the pipeline must reproduce.
type Expected struct {
	Roundtrip       int      `json:"roundtrip"`
	KeyframeQueries int      `json:"keyframe_queries"`
	FragmentsOK     int      `json:"fragments_ok"`
	Gaps            int      `json:"gaps"`
	Recovered       int      `json:"recovered"`
	Unresolved      int      `json:"unresolved"`
	GapCodes        []string `json:"gap_codes,omitempty"`
}

// Manifest records everything needed to verify a repair run against the
// original bytes.
type Manifest struct {
	Seed        int64       `json:"seed"`
	Profile     string      `json:"profile"`
	Source      string      `json:"source"`
	Fingerprint string      `json:"fingerprint"`
	Fragments   []FragEntry `json:"fragments"`
	Expected    Expected    `json:"expected"`
}

// Generate builds the fixture media and its manifest. The damaged profile
// omits every sidx box and truncates the last fragment's mdat tail; both
// defects are deterministic functions of the seed-driven layout.
func Generate(spec Spec) (*Manifest, error) {
	if spec.Profile != "clean" && spec.Profile != "damaged" {
		return nil, fmt.Errorf("unknown profile %q", spec.Profile)
	}
	if err := os.MkdirAll(spec.Dir, 0o755); err != nil {
		return nil, err
	}
	md := generateData(spec.Seed)
	damaged := spec.Profile == "damaged"

	tmp := filepath.Join(spec.Dir, ".full.tmp")
	defer os.Remove(tmp)
	f, err := os.Create(tmp)
	if err != nil {
		return nil, err
	}
	w := mp4.NewWriter(f)

	if err := writePayload(w, mp4.BoxTypeFtyp(), &mp4.Ftyp{
		MajorBrand:   [4]byte{'i', 's', 'o', 'm'},
		MinorVersion: 1,
		CompatibleBrands: []mp4.CompatibleBrandElem{
			{CompatibleBrand: [4]byte{'i', 's', 'o', 'm'}},
			{CompatibleBrand: [4]byte{'i', 's', 'o', '6'}},
		},
	}); err != nil {
		return nil, err
	}

	// Chapter mdat precedes moov so stco is known in one pass.
	var chapterPayload []byte
	for _, c := range md.chapters {
		chapterPayload = append(chapterPayload, c.data...)
	}
	chapterBi, err := startBox(w, mp4.BoxTypeMdat())
	if err != nil {
		return nil, err
	}
	chapterOff := int64(chapterBi.Offset) + int64(chapterBi.HeaderSize)
	if _, err := w.Write(chapterPayload); err != nil {
		return nil, err
	}
	if _, err := w.EndBox(); err != nil { // mdat
		return nil, err
	}
	if err := writeMoov(w, md, chapterOff); err != nil {
		return nil, err
	}

	// Dry-run one moof to learn its size (trun data offsets are fixed-width,
	// so the size is layout-final).
	dry, err := os.CreateTemp(spec.Dir, "moof-dry-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(dry.Name())
	moofSize, err := writeMoof(mp4.NewWriter(dry), 0, &md.frags[0], [3]int32{})
	if err != nil {
		return nil, err
	}
	dry.Close()

	var frags []FragEntry
	cut := int64(-1)
	for i := 0; i < FragCount; i++ {
		fr := &md.frags[i]
		payload, subLen, id3Len := fragPayload(fr)
		for e, msg := range fr.emsgs {
			pts := uint64(i*VideoPerFrag*VideoDur + e*EmsgDur)
			if err := writeEmsg(w, uint32(i*EmsgPerFrag+e+1), pts, msg); err != nil {
				return nil, err
			}
		}
		if !damaged {
			if err := writeSidx(w, i, uint32(moofSize)+uint32(8+len(payload))); err != nil {
				return nil, err
			}
		}
		moofStart, err := f.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, err
		}
		vidOff := moofSize + 8 + int64(subLen+id3Len)
		offsets := [3]int32{
			int32(vidOff),
			int32(moofSize + 8),
			int32(moofSize + 8 + int64(subLen)),
		}
		if _, err := writeMoof(w, i, fr, offsets); err != nil {
			return nil, err
		}
		if _, err := startBox(w, mp4.BoxTypeMdat()); err != nil {
			return nil, err
		}
		if _, err := w.Write(payload); err != nil {
			return nil, err
		}
		if _, err := w.EndBox(); err != nil { // mdat
			return nil, err
		}
		mdatEnd, err := f.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, err
		}
		frags = append(frags, FragEntry{ID: i, Offset: moofStart, Size: mdatEnd - moofStart, Complete: true})
		if damaged && i == FragCount-1 {
			// Cut the mdat tail right after video sample DamagedKeep-1.
			cut = moofStart + vidOff
			for _, s := range fr.video[:DamagedKeep] {
				cut += int64(len(s.data))
			}
		}
	}
	if err := f.Close(); err != nil {
		return nil, err
	}

	src := filepath.Join(spec.Dir, "source.mp4")
	if err := copyTruncated(tmp, src, cut); err != nil {
		return nil, err
	}
	return buildManifest(spec, src, frags, damaged)
}

// copyTruncated copies src to dst, truncating at cut when cut >= 0.
func copyTruncated(src, dst string, cut int64) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	r := io.Reader(in)
	if cut >= 0 {
		r = io.LimitReader(in, cut)
	}
	if _, err := io.Copy(out, r); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// buildManifest hashes the final file and its complete fragments and fills
// in the expected acceptance metrics.
func buildManifest(spec Spec, src string, frags []FragEntry, damaged bool) (*Manifest, error) {
	f, err := os.Open(src)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	m := &Manifest{
		Seed:        spec.Seed,
		Profile:     spec.Profile,
		Source:      src,
		Fingerprint: hex.EncodeToString(h.Sum(nil)),
	}
	keptVideo := FragCount * VideoPerFrag
	fragOK := FragCount
	if damaged {
		keptVideo = (FragCount-1)*VideoPerFrag + DamagedKeep
		fragOK = FragCount - 1
		frags[len(frags)-1].Complete = false
	}
	for _, fe := range frags {
		if !fe.Complete {
			m.Fragments = append(m.Fragments, fe)
			continue
		}
		fh := sha256.New()
		if _, err := io.Copy(fh, io.NewSectionReader(f, fe.Offset, fe.Size)); err != nil {
			return nil, err
		}
		fe.SHA256 = hex.EncodeToString(fh.Sum(nil))
		m.Fragments = append(m.Fragments, fe)
	}
	m.Expected = Expected{
		Roundtrip:       keptVideo,
		KeyframeQueries: keptVideo + FragCount*(SubPerFrag+ID3PerFrag+EmsgPerFrag) + ChapterTotal,
		FragmentsOK:     fragOK,
	}
	if damaged {
		m.Expected.Gaps = 2
		m.Expected.Recovered = 1
		m.Expected.Unresolved = 1
		m.Expected.GapCodes = []string{"F1004", "F1005"}
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(spec.Dir, "manifest.json"), data, 0o644); err != nil {
		return nil, err
	}
	return m, nil
}

// sampleData is one generated sample payload with its timing marks.
type sampleData struct {
	data []byte
	sync bool
	cto  int32
}

// fragData holds everything one fragment carries.
type fragData struct {
	video []sampleData
	subs  []sampleData
	id3   []sampleData
	emsgs [][]byte // emsg message payloads
}

// mediaData is the full generated content before serialization.
type mediaData struct {
	frags    []fragData
	chapters []sampleData
}

// uuid identifies mediarc SEI user data.
var seiUUID = [16]byte{0x6d, 0x65, 0x64, 0x69, 0x61, 0x72, 0x63, 0x2d,
	0x73, 0x65, 0x69, 0x2d, 0x30, 0x30, 0x30, 0x31}

// generateData derives all sample payloads from the seed. Byte content is
// deterministic; counts come from the layout constants only.
func generateData(seed int64) *mediaData {
	rng := rand.New(rand.NewPCG(uint64(seed), uint64(seed)^0x9e3779b97f4a7c15))
	md := &mediaData{}
	for f := 0; f < FragCount; f++ {
		fr := fragData{}
		for s := 0; s < VideoPerFrag; s++ {
			fr.video = append(fr.video, sampleData{
				data: avcSample(rng, f, s, s%SyncEvery == 0),
				sync: s%SyncEvery == 0,
				cto:  int32((s % 3) * 1000), // exercise composition offsets
			})
		}
		for s := 0; s < SubPerFrag; s++ {
			fr.subs = append(fr.subs, sampleData{
				data: []byte(fmt.Sprintf("cue f%02d s%02d %08x", f, s, rng.Uint32())),
			})
		}
		for s := 0; s < ID3PerFrag; s++ {
			fr.id3 = append(fr.id3, sampleData{
				data: []byte(fmt.Sprintf("ID3:mediarc f%02d s%02d %08x", f, s, rng.Uint32())),
			})
		}
		for e := 0; e < EmsgPerFrag; e++ {
			fr.emsgs = append(fr.emsgs,
				[]byte(fmt.Sprintf("emsg f%02d e%02d %08x", f, e, rng.Uint32())))
		}
		md.frags = append(md.frags, fr)
	}
	for c := 0; c < ChapterTotal; c++ {
		md.chapters = append(md.chapters, sampleData{
			data: []byte(fmt.Sprintf("chapter %02d %08x", c, rng.Uint32())),
		})
	}
	return md
}

// avcSample builds one AVCC sample: a slice NAL (IDR on sync samples) plus
// an SEI user-data NAL carrying a deterministic text tag.
func avcSample(rng *rand.Rand, frag, idx int, sync bool) []byte {
	var nal0 byte = 0x41 // non-IDR slice
	if sync {
		nal0 = 0x65 // IDR slice
	}
	slice := append([]byte{nal0}, rngBytes(rng, 8+rng.IntN(24))...)
	text := fmt.Sprintf("mediarc-sei f%02d s%02d", frag, idx)
	sei := []byte{0x06, 0x05, byte(16 + len(text))}
	sei = append(sei, seiUUID[:]...)
	sei = append(sei, text...)
	var out []byte
	out = appendNAL(out, slice)
	out = appendNAL(out, sei)
	return out
}

// appendNAL appends one AVCC length-prefixed NAL unit.
func appendNAL(dst, nal []byte) []byte {
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(nal)))
	dst = append(dst, hdr[:]...)
	return append(dst, nal...)
}

// rngBytes returns n deterministic pseudo-random bytes.
func rngBytes(rng *rand.Rand, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(rng.Uint32())
	}
	return b
}


// --- box writing helpers (go-mp4 writer) ---

func startBox(w *mp4.Writer, typ mp4.BoxType) (*mp4.BoxInfo, error) {
	return w.StartBox(&mp4.BoxInfo{Type: typ})
}

func writePayload(w *mp4.Writer, typ mp4.BoxType, payload mp4.IImmutableBox) error {
	if _, err := startBox(w, typ); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, payload, mp4.Context{}); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

var identityMatrix = [9]int32{0x10000, 0, 0, 0, 0x10000, 0, 0, 0, 0x40000000}

func fullBox(version uint8, flags uint32) mp4.FullBox {
	return mp4.FullBox{Version: version,
		Flags: [3]uint8{byte(flags >> 16), byte(flags >> 8), byte(flags)}}
}

// writeMoov writes the movie box: mvhd, four traks and mvex. chapterOff is
// the absolute payload offset of the already-written chapter mdat.
func writeMoov(w *mp4.Writer, md *mediaData, chapterOff int64) error {
	if _, err := startBox(w, mp4.BoxTypeMoov()); err != nil {
		return err
	}
	if err := writePayload(w, mp4.BoxTypeMvhd(), &mp4.Mvhd{
		FullBox:     fullBox(0, 0),
		Timescale:   TextScale,
		DurationV0:  FragCount * TextScale,
		Rate:        0x10000,
		Volume:      0x100,
		Matrix:      identityMatrix,
		NextTrackID: 5,
	}); err != nil {
		return err
	}
	if err := writeTrak(w, TrackVideo, "vide", VideoScale, FragCount*VideoPerFrag*VideoDur, 0); err != nil {
		return err
	}
	if err := writeTrak(w, TrackSubtitle, "sbtl", TextScale, FragCount*TextScale, 0); err != nil {
		return err
	}
	if err := writeTrak(w, TrackMeta, "meta", TextScale, FragCount*TextScale, MetaEditShift); err != nil {
		return err
	}
	if err := writeChapterTrak(w, md, chapterOff); err != nil {
		return err
	}
	if _, err := startBox(w, mp4.BoxTypeMvex()); err != nil {
		return err
	}
	for _, id := range []uint32{TrackVideo, TrackSubtitle, TrackMeta} {
		if err := writePayload(w, mp4.BoxTypeTrex(), &mp4.Trex{
			FullBox: fullBox(0, 0),
			TrackID: id,
		}); err != nil {
			return err
		}
	}
	if _, err := w.EndBox(); err != nil { // mvex
		return err
	}
	_, err := w.EndBox() // moov
	return err
}

// writeTrak writes one fragmented track (tkhd, mdia with mdhd/hdlr, and an
// edit list when editShift is non-zero).
func writeTrak(w *mp4.Writer, id uint32, handler string, scale, duration uint32, editShift int32) error {
	if _, err := startBox(w, mp4.BoxTypeTrak()); err != nil {
		return err
	}
	if err := writePayload(w, mp4.BoxTypeTkhd(), &mp4.Tkhd{
		FullBox:    fullBox(0, 7),
		TrackID:    id,
		DurationV0: FragCount * TextScale,
		Matrix:     identityMatrix,
	}); err != nil {
		return err
	}
	if editShift != 0 {
		if _, err := startBox(w, mp4.BoxTypeEdts()); err != nil {
			return err
		}
		if err := writePayload(w, mp4.BoxTypeElst(), &mp4.Elst{
			FullBox:    fullBox(0, 0),
			EntryCount: 1,
			Entries: []mp4.ElstEntry{{
				SegmentDurationV0: duration,
				MediaTimeV0:       editShift,
				MediaRateInteger:  1,
			}},
		}); err != nil {
			return err
		}
		if _, err := w.EndBox(); err != nil { // edts
			return err
		}
	}
	if err := writeMdia(w, id, handler, scale, duration, nil, 0); err != nil {
		return err
	}
	_, err := w.EndBox() // trak
	return err
}

// writeMdia writes mdia with mdhd and hdlr; when stbl is non-nil it also
// writes minf/stbl via the provided callback.
func writeMdia(w *mp4.Writer, id uint32, handler string, scale, duration uint32,
	stbl func(w *mp4.Writer) error, chapterOff int64) error {
	if _, err := startBox(w, mp4.BoxTypeMdia()); err != nil {
		return err
	}
	if err := writePayload(w, mp4.BoxTypeMdhd(), &mp4.Mdhd{
		FullBox:    fullBox(0, 0),
		Timescale:  scale,
		DurationV0: duration,
		Language:   [3]byte{'e', 'n', 'g'},
	}); err != nil {
		return err
	}
	var htype [4]byte
	copy(htype[:], handler)
	if err := writePayload(w, mp4.BoxTypeHdlr(), &mp4.Hdlr{
		FullBox:     fullBox(0, 0),
		HandlerType: htype,
		Name:        "mediarc-" + handler,
	}); err != nil {
		return err
	}
	if stbl != nil {
		if _, err := startBox(w, mp4.BoxTypeMinf()); err != nil {
			return err
		}
		if _, err := startBox(w, mp4.BoxTypeStbl()); err != nil {
			return err
		}
		if err := stbl(w); err != nil {
			return err
		}
		if _, err := w.EndBox(); err != nil { // stbl
			return err
		}
		if _, err := w.EndBox(); err != nil { // minf
			return err
		}
	}
	_, err := w.EndBox() // mdia
	return err
}

// writeChapterTrak writes the static chapter track with moov sample tables
// (stts/ctts/stsz/stsc/stco) pointing at the chapter mdat payload.
func writeChapterTrak(w *mp4.Writer, md *mediaData, chapterOff int64) error {
	if _, err := startBox(w, mp4.BoxTypeTrak()); err != nil {
		return err
	}
	if err := writePayload(w, mp4.BoxTypeTkhd(), &mp4.Tkhd{
		FullBox:    fullBox(0, 7),
		TrackID:    TrackChapter,
		DurationV0: ChapterTotal * ChapterDur,
		Matrix:     identityMatrix,
	}); err != nil {
		return err
	}
	stbl := func(w *mp4.Writer) error {
		if err := writePayload(w, mp4.BoxTypeStts(), &mp4.Stts{
			FullBox:    fullBox(0, 0),
			EntryCount: 1,
			Entries:    []mp4.SttsEntry{{SampleCount: ChapterTotal, SampleDelta: ChapterDur}},
		}); err != nil {
			return err
		}
		if err := writePayload(w, mp4.BoxTypeCtts(), &mp4.Ctts{
			FullBox:    fullBox(0, 0),
			EntryCount: 1,
			Entries:    []mp4.CttsEntry{{SampleCount: ChapterTotal, SampleOffsetV0: 0}},
		}); err != nil {
			return err
		}
		sizes := make([]uint32, len(md.chapters))
		for i, c := range md.chapters {
			sizes[i] = uint32(len(c.data))
		}
		if err := writePayload(w, mp4.BoxTypeStsz(), &mp4.Stsz{
			FullBox:     fullBox(0, 0),
			SampleCount: ChapterTotal,
			EntrySize:   sizes,
		}); err != nil {
			return err
		}
		if err := writePayload(w, mp4.BoxTypeStsc(), &mp4.Stsc{
			FullBox:    fullBox(0, 0),
			EntryCount: 1,
			Entries: []mp4.StscEntry{{
				FirstChunk: 1, SamplesPerChunk: ChapterTotal, SampleDescriptionIndex: 1,
			}},
		}); err != nil {
			return err
		}
		return writePayload(w, mp4.BoxTypeStco(), &mp4.Stco{
			FullBox:     fullBox(0, 0),
			EntryCount:  1,
			ChunkOffset: []uint32{uint32(chapterOff)},
		})
	}
	if err := writeMdia(w, TrackChapter, "text", TextScale, ChapterTotal*ChapterDur, stbl, chapterOff); err != nil {
		return err
	}
	_, err := w.EndBox() // trak
	return err
}

// --- fragment writing ---

// writeEmsg writes one version-1 emsg box.
func writeEmsg(w *mp4.Writer, id uint32, pts uint64, msg []byte) error {
	return writePayload(w, mp4.BoxTypeEmsg(), &mp4.Emsg{
		FullBox:          fullBox(1, 0),
		SchemeIdUri:      "urn:mediarc:emsg",
		Value:            "v1",
		Timescale:        VideoScale,
		PresentationTime: pts,
		EventDuration:    EmsgDur,
		Id:               id,
		MessageData:      msg,
	})
}

// writeSidx writes one sidx referencing the following moof+mdat pair.
func writeSidx(w *mp4.Writer, fragIdx int, refSize uint32) error {
	return writePayload(w, mp4.BoxTypeSidx(), &mp4.Sidx{
		FullBox:                    fullBox(0, 0),
		ReferenceID:                TrackVideo,
		Timescale:                  VideoScale,
		EarliestPresentationTimeV0: uint32(fragIdx * VideoPerFrag * VideoDur),
		FirstOffsetV0:              0,
		ReferenceCount:             1,
		References: []mp4.SidxReference{{
			ReferencedSize:      refSize,
			SubsegmentDuration:  VideoPerFrag * VideoDur,
			StartsWithSAP:       true,
			SAPType:             1,
		}},
	})
}

// writeTraf writes one traf with explicit per-sample duration/size/flags/cto.
func writeTraf(w *mp4.Writer, trackID uint32, base uint64, samples []sampleData, dur uint32, dataOffset int32) error {
	if _, err := startBox(w, mp4.BoxTypeTraf()); err != nil {
		return err
	}
	if err := writePayload(w, mp4.BoxTypeTfhd(), &mp4.Tfhd{
		FullBox: fullBox(0, 0x020000), // default-base-is-moof
		TrackID: trackID,
	}); err != nil {
		return err
	}
	if err := writePayload(w, mp4.BoxTypeTfdt(), &mp4.Tfdt{
		FullBox:               fullBox(1, 0),
		BaseMediaDecodeTimeV1: base,
	}); err != nil {
		return err
	}
	entries := make([]mp4.TrunEntry, len(samples))
	for i, s := range samples {
		flags := uint32(0x01010000) // depends_on=1, is_non_sync=1
		if s.sync {
			flags = 0x02000000 // depends_on=2, sync
		}
		entries[i] = mp4.TrunEntry{
			SampleDuration:                dur,
			SampleSize:                    uint32(len(s.data)),
			SampleFlags:                   flags,
			SampleCompositionTimeOffsetV0: uint32(s.cto),
		}
	}
	if err := writePayload(w, mp4.BoxTypeTrun(), &mp4.Trun{
		FullBox:     fullBox(0, 0x000f01), // data-offset + duration + size + flags + cto
		SampleCount: uint32(len(samples)),
		DataOffset:  dataOffset,
		Entries:     entries,
	}); err != nil {
		return err
	}
	_, err := w.EndBox() // traf
	return err
}

// writeMoof writes one moof for fragment fragIdx. dataOffsets are the trun
// data offsets of the video, subtitle and meta trafs.
func writeMoof(w *mp4.Writer, fragIdx int, fr *fragData, dataOffsets [3]int32) (int64, error) {
	if _, err := startBox(w, mp4.BoxTypeMoof()); err != nil {
		return 0, err
	}
	if err := writePayload(w, mp4.BoxTypeMfhd(), &mp4.Mfhd{
		FullBox:        fullBox(0, 0),
		SequenceNumber: uint32(fragIdx + 1),
	}); err != nil {
		return 0, err
	}
	base := int64(fragIdx)
	if err := writeTraf(w, TrackVideo, uint64(base*VideoPerFrag*VideoDur), fr.video, VideoDur, dataOffsets[0]); err != nil {
		return 0, err
	}
	if err := writeTraf(w, TrackSubtitle, uint64(base*SubPerFrag*SubDur), fr.subs, SubDur, dataOffsets[1]); err != nil {
		return 0, err
	}
	if err := writeTraf(w, TrackMeta, uint64(base*ID3PerFrag*ID3Dur+MetaEditShift), fr.id3, ID3Dur, dataOffsets[2]); err != nil {
		return 0, err
	}
	bi, err := w.EndBox() // moof
	if err != nil {
		return 0, err
	}
	return int64(bi.Size), nil
}

// fragPayload concatenates the fragment's mdat payload: subtitle, then ID3,
// then video samples.
func fragPayload(fr *fragData) (payload []byte, subLen, id3Len int) {
	for _, s := range fr.subs {
		payload = append(payload, s.data...)
	}
	subLen = len(payload)
	for _, s := range fr.id3 {
		payload = append(payload, s.data...)
	}
	id3Len = len(payload) - subLen
	for _, s := range fr.video {
		payload = append(payload, s.data...)
	}
	return payload, subLen, id3Len
}
