package media

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// FingerprintInput is the normalized sample stream for one segment. Frames
// are the presentation-order bytes AFTER rotation, crop and color
// normalization, so identical content yields an identical fingerprint even
// when the coded containers differ.
type FingerprintInput struct {
	SegmentID       string
	Source          string
	TrackIndex      int
	Normalization   Normalization
	// VideoSamples holds one deterministic hash per normalized video frame.
	VideoSamples [][]byte
	// AudioSamples holds one deterministic hash per normalized audio block.
	AudioSamples [][]byte
}

// Fingerprint is the content identity plus the exact provenance it is valid
// for. A cached hit is only reused when every provenance field matches.
type Fingerprint struct {
	Hash             string `json:"hash"`
	SourceSHA        string `json:"source_sha256"`
	TrackIndex       int    `json:"track_index"`
	NormalizationKey string `json:"normalization_key"`
}

// ComputeFingerprint folds the normalized samples and the normalization
// parameters into one stable content SHA-256. The hash deliberately does NOT
// include the source digest so that byte-identical content from different
// origins collides (and is then deduped). Source provenance is carried and
// validated separately through Matches before any cache reuse.
func ComputeFingerprint(in FingerprintInput, sourceSHA string) (Fingerprint, error) {
	normKey, err := NormalizationKey(in.Normalization)
	if err != nil {
		return Fingerprint{}, WrapError(StageFingerprint, KindArgument, "normalization key", err)
	}
	h := sha256.New()
	writeHashLine(h, "norm", normKey)
	writeHashLine(h, "track", itoa(in.TrackIndex))
	for i, s := range in.VideoSamples {
		writeHashLine(h, "v", itoa(i))
		h.Write(s)
	}
	for i, s := range in.AudioSamples {
		writeHashLine(h, "a", itoa(i))
		h.Write(s)
	}
	return Fingerprint{
		Hash:             hex.EncodeToString(h.Sum(nil)),
		SourceSHA:        sourceSHA,
		TrackIndex:       in.TrackIndex,
		NormalizationKey: normKey,
	}, nil
}

// NormalizationKey renders the adjudicated presentation transform as a
// canonical JSON string used both inside the fingerprint and as a cache
// validity field.
func NormalizationKey(n Normalization) (string, error) {
	b, err := json.Marshal(n)
	if err != nil {
		return "", WrapError(StageFingerprint, KindArgument, "marshal normalization", err)
	}
	return string(b), nil
}

// Matches reports whether a cached fingerprint is valid for the requested
// source digest, track and normalization. Any mismatch means the caller must
// discard the cache entry and recompute.
func (f Fingerprint) Matches(sourceSHA string, track int, norm Normalization) bool {
	key, err := NormalizationKey(norm)
	if err != nil {
		return false
	}
	return f.SourceSHA == sourceSHA &&
		f.TrackIndex == track &&
		f.NormalizationKey == key
}

// writeHashLine prefixes each field with a length-tagged marker so that
// concatenated variable-length inputs cannot be ambiguously fused.
func writeHashLine(h interface{ Write([]byte) (int, error) }, tag, val string) {
	var buf [32]byte
	h.Write([]byte(tag))
	h.Write([]byte(":"))
	n := len(val)
	i := len(buf)
	if n == 0 {
		buf[i-1] = '0'
		i--
	} else {
		for n > 0 {
			i--
			buf[i] = byte('0' + n%10)
			n /= 10
		}
	}
	h.Write(buf[i:])
	h.Write([]byte(":"))
	h.Write([]byte(val))
}

// SampleHash is a small helper producing a stable per-frame sample digest.
func SampleHash(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}
