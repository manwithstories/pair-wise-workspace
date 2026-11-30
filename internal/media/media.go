// Package media holds the codec-agnostic element model shared by the segmenter,
// silence detector, fingerprint and transcoder. Elements carry their unified
// microsecond timeline, the originating RTP packets and the original receive
// sequence numbers so every downstream product can be traced to the wire.
package media

import (
	"fmt"
	"time"

	"archivectl/internal/clock"
)

// Kind is a media element kind.
type Kind string

const (
	ElementVideo Kind = "video"
	ElementAudio Kind = "audio"
)

// AudioSpec is the decoded audio format used by analysis and encoding.
type AudioSpec struct {
	SampleRate int    `json:"sample_rate"`
	Channels   int    `json:"channels"`
	FrameSize  int    `json:"frame_size"`
	BitRate    int    `json:"bit_rate"`
	Codec      string `json:"codec"`
}

// DefaultAudioSpec is the fixed decode format for analysis.
func DefaultAudioSpec() AudioSpec {
	return AudioSpec{SampleRate: 48000, Channels: 2, FrameSize: 960, BitRate: 96000, Codec: "opus"}
}

// Samples returns the number of interleaved samples in a frame duration.
func (a AudioSpec) Samples(d time.Duration) int {
	return int(d.Microseconds() * int64(a.SampleRate) / 1_000_000)
}

// PTS returns the RTP-style tick position for a unified time.
func (a AudioSpec) Ticks(us int64) int64 {
	return us * int64(a.SampleRate) / 1_000_000
}

// VideoSpec describes the video stream.
type VideoSpec struct {
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	FPS         int    `json:"fps"`
	Codec       string `json:"codec"`
	PixelFormat string `json:"pixel_format"`
	Extra       []byte `json:"-"`
}

// DefaultVideoSpec is the synthesized archive format.
func DefaultVideoSpec() VideoSpec {
	return VideoSpec{Width: 640, Height: 360, FPS: 24, Codec: "h264", PixelFormat: "yuv420p"}
}

// VideoElement is one decoded video frame.
type VideoElement struct {
	Keyframe  bool     `json:"keyframe"`
	Index     int      `json:"index"`
	PTS       int64    `json:"pts_us"`
	Uncertain bool     `json:"uncertain"`
	RecvSeqs  []uint64 `json:"recv_seqs"`
	// Frame retains an opaque decoded picture handle until the segment is
	// encoded; the transcode engine owns its lifetime.
	Frame any `json:"-"`
}

// AudioElement is one decoded audio frame of PCM floats in the analysis format.
type AudioElement struct {
	Index     int       `json:"index"`
	PTS       int64     `json:"pts_us"`
	Samples   int       `json:"samples"`
	Data      []float32 `json:"-"`
	Uncertain bool      `json:"uncertain"`
	Missing   bool      `json:"missing"`
	RecvSeqs  []uint64  `json:"recv_seqs"`
}

// Segment is a cuttable range bounded by keyframes.
type Segment struct {
	Index        int        `json:"index"`
	FromUS       int64      `json:"from_us"`
	ToUS         int64      `json:"to_us"`
	FromVideoIdx int        `json:"from_video_idx"`
	ToVideoIdx   int        `json:"to_video_idx"`
	Truncated    bool       `json:"truncated"`
	TruncReason  string     `json:"trunc_reason,omitempty"`
	Uncertain    bool       `json:"uncertain"`
	FirstRecv    uint64     `json:"first_recv_seq"`
	LastRecv     uint64     `json:"last_recv_seq"`
	RTP          []SeqRange `json:"rtp_ranges,omitempty"`
}

// SeqRange is an inclusive range of original receive sequence numbers.
type SeqRange struct {
	First uint64 `json:"first"`
	Last  uint64 `json:"last"`
}

// Duration returns the segment length.
func (s Segment) Duration() time.Duration { return time.Duration(s.ToUS-s.FromUS) * time.Microsecond }

// String renders a compact description.
func (s Segment) String() string {
	return fmt.Sprintf("segment %d [%.3fs,%.3fs) uncertain=%t truncated=%t",
		s.Index, float64(s.FromUS)/1e6, float64(s.ToUS)/1e6, s.Uncertain, s.Truncated)
}

// Sample maps a unified time through a timeline.
func Sample(tl *clock.Timeline, ssrc uint32, ts uint32) clock.Sample { return tl.Map(ssrc, ts) }

// AudioFrame is one decoded PCM frame in the analysis format, carried from the
// decode stage to the segment encoder.
type AudioFrame struct {
	PTS     int64     `json:"pts_us"`
	Samples int       `json:"samples"`
	Data    []float32 `json:"-"`
	Missing bool      `json:"missing"`
}
