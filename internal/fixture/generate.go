// Package fixture generates deterministic MP4/MOV sample media: a clean
// profile and a damaged profile (truncated mdat tail, missing sidx). All
// damage is derived from a fixed seed, never from external material.
package fixture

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
