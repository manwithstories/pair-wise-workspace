// Package fingerprint derives a content fingerprint for each finished segment
// from canonical decoded audio windows and video keyframe digests. Identical
// fingerprints under identical parameters collapse to a single artifact while
// every contributing source range is retained for the manifest.
package fingerprint

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"sort"
)

// SampleRate is the canonical audio rate used for hashing.
const SampleRate = 16000

// WindowSamples is the canonical window length fed to the audio digest.
const WindowSamples = 1600 // 100ms

// VideoDigest is a keyframe digest: the byte length plus frame index.
type VideoDigest struct {
	Index  int    `json:"index"`
	KeyLen int    `json:"key_len"`
	Hash   string `json:"hash"`
}

// SourceRange records one producer's input range for a deduplicated artifact.
type SourceRange struct {
	FirstRecv uint64 `json:"first_recv_seq"`
	LastRecv  uint64 `json:"last_recv_seq"`
	FromUS    int64  `json:"from_us"`
	ToUS      int64  `json:"to_us"`
	Product   int    `json:"product_index"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Params are the processing settings that make fingerprints comparable.
type Params struct {
	TargetBitrate int     `json:"target_bitrate"`
	AudioCodec    string  `json:"audio_codec"`
	VideoCodec    string  `json:"video_codec"`
	SegmentMaxMS  int64   `json:"segment_max_ms"`
	ThresholdDBFS float64 `json:"silence_threshold_dbfs"`
}

// Key builds the canonical parameter digest that scopes deduplication.
func (p Params) Key() string {
	return fmt.Sprintf("v=%d|vb=%T|a=%s|v=%s|max=%d|thr=%.2f", p.TargetBitrate, p.TargetBitrate, p.AudioCodec, p.VideoCodec, p.SegmentMaxMS, p.ThresholdDBFS)
}

// AudioAccumulator reduces interleaved PCM to mono windows and hashes them in
// canonical order. Memory stays bounded: only window digests are retained.
type AudioAccumulator struct {
	carry   []float32
	sums    []byte // one digest per window, in order
	srcRate int
	ratio   int
	count   int
}

// NewAudioAccumulator resamples by integer decimation to the canonical rate.
func NewAudioAccumulator(srcRate, channels int) *AudioAccumulator {
	if channels <= 0 {
		channels = 2
	}
	ratio := srcRate / SampleRate
	if ratio < 1 {
		ratio = 1
	}
	return &AudioAccumulator{srcRate: srcRate, ratio: ratio, count: channels}
}

// Add feeds interleaved samples; it keeps only the mono running window.
func (a *AudioAccumulator) Add(interleaved []float32) {
	step := a.count * a.ratio
	for i := 0; i+a.count <= len(interleaved); i += step {
		var v float32
		for c := 0; c < a.count; c++ {
			v += interleaved[i+c]
		}
		a.carry = append(a.carry, v/float32(a.count))
		for len(a.carry) >= WindowSamples {
			a.emitWindow(a.carry[:WindowSamples])
			a.carry = append(a.carry[:0], a.carry[WindowSamples:]...)
		}
	}
}

func (a *AudioAccumulator) emitWindow(w []float32) {
	buf := make([]byte, len(w)*4)
	var peak float32
	for i, v := range w {
		// Canonicalise near-silence so codec noise does not change the digest.
		if math.Abs(float64(v)) < 1e-4 {
			v = 0
		}
		if v > peak || -v > peak {
			peak = float32(math.Abs(float64(v)))
		}
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(v))
	}
	binary.LittleEndian.PutUint32(buf[:4], math.Float32bits(peak))
	sum := sha256.Sum256(buf)
	a.sums = append(a.sums, sum[:8]...)
}

// Digest returns the audio fingerprint over the accumulated windows.
func (a *AudioAccumulator) Digest() string {
	if len(a.sums) == 0 {
		return ""
	}
	h := sha256.New()
	h.Write([]byte("audio-v1"))
	h.Write(a.sums)
	return hex.EncodeToString(h.Sum(nil))
}

// DigestVideo combines the keyframe digests into a stable fingerprint.
func DigestVideo(digests []VideoDigest) string {
	if len(digests) == 0 {
		return ""
	}
	sorted := append([]VideoDigest(nil), digests...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Index < sorted[j].Index })
	h := sha256.New()
	h.Write([]byte("video-v1"))
	for _, d := range sorted {
		var idx [8]byte
		binary.LittleEndian.PutUint64(idx[:], uint64(d.Index))
		h.Write(idx[:])
		h.Write([]byte(d.Hash))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// KeyframeDigest hashes one keyframe's encoded payload.
func KeyframeDigest(index int, payload []byte) VideoDigest {
	sum := sha256.Sum256(payload)
	return VideoDigest{Index: index, KeyLen: len(payload), Hash: hex.EncodeToString(sum[:12])}
}

// Fingerprint is the combined content identity of a segment.
type Fingerprint struct {
	Audio    string `json:"audio"`
	Video    string `json:"video"`
	Value    string `json:"value"`
	ParamKey string `json:"param_key"`
}

// New combines audio and video digests under the parameter scope.
func New(audio, video string, params Params) Fingerprint {
	h := sha256.New()
	h.Write([]byte(audio))
	h.Write([]byte(video))
	h.Write([]byte(params.Key()))
	return Fingerprint{
		Audio:    audio,
		Video:    video,
		Value:    hex.EncodeToString(h.Sum(nil)),
		ParamKey: params.Key(),
	}
}

// Deduper keeps the first artifact for each fingerprint and accumulates the
// source ranges of every duplicate.
type Deduper struct {
	seen    map[string]int
	dups    int
	sources []SourceRange
}

// NewDeduper creates an empty deduplication index.
func NewDeduper() *Deduper {
	return &Deduper{seen: map[string]int{}}
}

// Classify returns the kept artifact index and whether this fingerprint is new.
func (d *Deduper) Classify(fp Fingerprint, src SourceRange) (int, bool) {
	if idx, ok := d.seen[fp.Value]; ok {
		d.dups++
		d.sources = append(d.sources, src)
		return idx, false
	}
	d.seen[fp.Value] = src.Product
	return src.Product, true
}

// Sources returns the accumulated duplicate source ranges.
func (d *Deduper) Sources() []SourceRange { return append([]SourceRange(nil), d.sources...) }

// Duplicates returns the number of collapsed duplicates.
func (d *Deduper) Duplicates() int { return d.dups }
