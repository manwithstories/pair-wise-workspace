// Package model defines the unified track, time and error records shared
// by every subsystem of the archive pipeline (demux, metadata
// normalisation, clock repair, indexing and chunked storage).
package model

// Rational is an exact integer rational used for time bases and drift
// factors. Den is always > 0 and the fraction is kept normalised.
type Rational struct {
	Num int64 `json:"num"`
	Den int64 `json:"den"`
}

// Observation sources. Every raw metadata field keeps where it came from
// so conflicts between container, track and codec levels stay auditable.
const (
	SrcDisplayMatrix = "container:display_matrix"
	SrcRotateTag     = "container:tag:rotate"
	SrcClap          = "container:clap"
	SrcCodedSize     = "codec:coded_size"
	SrcCodecColor    = "codec:color_params"
	SrcColorTag      = "container:tag:color"
)

// Media types as canonical strings.
const (
	MediaVideo = "video"
	MediaAudio = "audio"
	MediaOther = "other"
)

// Observation is one raw metadata value together with its origin.
type Observation struct {
	Source string `json:"source"`
	Value  string `json:"value"`
}

// TrackRecord is the canonical, normalised description of one stream.
// Raw observations are preserved alongside the canonical values.
type TrackRecord struct {
	AssetID           string        `json:"asset_id"`
	StreamIndex       int           `json:"stream_index"`
	MediaType         string        `json:"media_type"`
	Codec             string        `json:"codec"`
	TimeBase          Rational      `json:"time_base"`
	Width             int           `json:"width"`
	Height            int           `json:"height"`
	RotationObs       []Observation `json:"rotation_obs,omitempty"`
	CropObs           []Observation `json:"crop_obs,omitempty"`
	ColorObs          []Observation `json:"color_obs,omitempty"`
	CanonicalRotation string        `json:"canonical_rotation"`
	CanonicalCrop     string        `json:"canonical_crop"`
	CanonicalColor    string        `json:"canonical_color"`
}

// PacketRecord is one demuxed access unit. PTS/DTS/Duration are raw
// values in the track time base before clock repair.
type PacketRecord struct {
	AssetID     string `json:"asset_id"`
	StreamIndex int    `json:"stream_index"`
	PacketIndex int64  `json:"packet_index"`
	PTS         int64  `json:"pts"`
	DTS         int64  `json:"dts"`
	Duration    int64  `json:"duration"`
	Keyframe    bool   `json:"keyframe"`
	Offset      int64  `json:"offset"`
	Size        int    `json:"size"`
}

// Shared error codes.
const (
	ErrBoxSize         = "BOX_SIZE_OUT_OF_BOUNDS"
	ErrDemux           = "DEMUX_FAILURE"
	ErrMetaConflict    = "METADATA_CONFLICT"
	ErrClockWrapAmbig  = "CLOCK_WRAP_AMBIGUOUS"
	ErrClockWrap       = "CLOCK_WRAP_UNROLLED"
	ErrClockDrift      = "CLOCK_DRIFT_CORRECTED"
	ErrClockOrder      = "CLOCK_DECODE_ORDER"
	ErrInputChanged    = "INPUT_DIGEST_MISMATCH"
	ErrConfigChanged   = "CONFIG_DIGEST_MISMATCH"
	ErrChunkCorrupt    = "COMMITTED_CHUNK_CORRUPT"
	ErrCheckpoint      = "CHECKPOINT_INVALID"
	ErrQuarantined     = "SEGMENT_QUARANTINED"
)

// ErrorRecord is the shared error model. Fields that do not apply to a
// given error are set to -1 (numeric) or left empty.
type ErrorRecord struct {
	Code        string `json:"code"`
	AssetID     string `json:"asset_id"`
	StreamIndex int    `json:"stream_index"`
	PacketIndex int64  `json:"packet_index"`
	ByteOffset  int64  `json:"byte_offset"`
	ChunkNo     int    `json:"chunk_no"`
	Recoverable bool   `json:"recoverable"`
	Detail      string `json:"detail"`
}

// NewError builds an ErrorRecord with the not-applicable sentinels set.
func NewError(code, asset string, recoverable bool, detail string) ErrorRecord {
	return ErrorRecord{
		Code:        code,
		AssetID:     asset,
		StreamIndex: -1,
		PacketIndex: -1,
		ByteOffset:  -1,
		ChunkNo:     -1,
		Recoverable: recoverable,
		Detail:      detail,
	}
}
