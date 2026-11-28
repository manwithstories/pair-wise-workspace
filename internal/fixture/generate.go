// Package fixture generates deterministic MP4/MOV sample media: a clean
// profile and a damaged profile (truncated mdat tail, missing sidx). All
// damage is derived from a fixed seed, never from external material.
// Package fixture generates deterministic MP4/MOV sample media: a clean
// profile and a damaged profile (truncated mdat tail, missing sidx). All
// damage is derived from a fixed seed, never from external material.
package fixture

import (
	"encoding/binary"
	"fmt"
	"math/rand/v2"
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

// Generate builds the fixture media and its manifest. Implemented in the
// following patches.
func Generate(spec Spec) (*Manifest, error) {
	return nil, nil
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
