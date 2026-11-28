// Package manifest renders the deterministic HLS master and media
// playlists for a recovered multi-rendition archive and verifies their
// internal consistency. All playlist text is produced through the
// github.com/Eyevinn/hls-m3u8 library; this package adds the archive's
// ordering, hashing and verification contract on top.
package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"

	"github.com/Eyevinn/hls-m3u8/m3u8"

	"github.com/clearliu/archivectl/clock"
	"github.com/clearliu/archivectl/pipeline"
)

// SegmentEntry is one playlist line plus the data needed to verify it.
type SegmentEntry struct {
	URI      string
	Duration clock.Nanosecond
	HexHash  string
}

// VariantPlaylist holds one rendition's ordered segments.
type VariantPlaylist struct {
	Rendition  string
	Bandwidth  uint32
	Resolution string
	Segments   []SegmentEntry
}

// Bundle is the complete, ordered playlist input for one archive.
type Bundle struct {
	// Variants are kept in rendition order; the master playlist lists
	// them sorted by bandwidth so output is independent of map iteration.
	Variants []*VariantPlaylist
	// TargetDurationSeconds is the EXT-X-TARGETDURATION value.
	TargetDurationSeconds uint
}

// FromReport builds a Bundle from the fan-in report and the recovered
// layer segments, assigning deterministic per-rendition URIs.
func FromReport(layers map[string][]*pipeline.LayerSegment, renditions []pipeline.Rendition, targetDur uint) *Bundle {
	b := &Bundle{TargetDurationSeconds: targetDur}
	for _, r := range renditions {
		segs := layers[r.Name]
		vp := &VariantPlaylist{
			Rendition:  r.Name,
			Bandwidth:  r.Bandwidth,
			Resolution: r.Resolution,
		}
		for _, s := range segs {
			vp.Segments = append(vp.Segments, SegmentEntry{
				URI:      segmentURI(r.Name, s.Index),
				Duration: s.Duration,
				HexHash:  hex.EncodeToString(s.Hash[:]),
			})
		}
		b.Variants = append(b.Variants, vp)
	}
	return b
}

func segmentURI(rendition string, idx int) string {
	// Match the FFmpeg HLS muxer segment naming (<rendition>-NNNNN.ts).
	return rendition + "-" + padIndex(idx) + ".ts"
}

func padIndex(idx int) string {
	// Five-digit zero padding keeps lexicographic and numeric order equal.
	digits := []byte("00000")
	v := idx
	for i := 4; i >= 0; i-- {
		digits[i] = byte('0' + v%10)
		v /= 10
	}
	return string(digits)
}

// RenderedPlaylist is the on-disk filename plus its exact text content.
type RenderedPlaylist struct {
	Filename string
	Content  string
}

// Render produces the master playlist and one media playlist per variant.
// Output ordering is fully deterministic: variants sort by bandwidth and
// segments are already index-ordered.
func (b *Bundle) Render() (*RenderedPlaylist, []*RenderedPlaylist, error) {
	master := m3u8.NewMasterPlaylist()
	master.SetIndependentSegments(true)

	// Sort variants by bandwidth to remove map-iteration nondeterminism.
	variants := make([]*VariantPlaylist, len(b.Variants))
	copy(variants, b.Variants)
	sort.SliceStable(variants, func(i, j int) bool {
		return variants[i].Bandwidth < variants[j].Bandwidth
	})

	media := make([]*RenderedPlaylist, 0, len(variants))
	for _, vp := range variants {
		capacity := uint(len(vp.Segments))
		pl, err := m3u8.NewMediaPlaylist(0, capacity)
		if err != nil {
			return nil, nil, clock.NewFault(clock.FaultIO, -1, "manifest", "media playlist: %v", err)
		}
		pl.MediaType = m3u8.VOD
		pl.SetTargetDuration(b.TargetDurationSeconds)
		for _, seg := range vp.Segments {
			if err := pl.Append(seg.URI, seg.Duration.HLSSeconds(), ""); err != nil {
				return nil, nil, clock.NewFault(clock.FaultIO, -1, "manifest", "append segment: %v", err)
			}
		}
		pl.Close()
		filename := vp.Rendition + ".m3u8"
		media = append(media, &RenderedPlaylist{Filename: filename, Content: pl.Encode().String()})

		master.Append(filename, pl, m3u8.VariantParams{
			Bandwidth:  vp.Bandwidth,
			Resolution: vp.Resolution,
			Codecs:     "avc1.42E01E",
		})
	}
	masterBuf := master.Encode()
	return &RenderedPlaylist{Filename: "index.m3u8", Content: masterBuf.String()}, media, nil
}

// ManifestSHA256 hashes the canonical concatenation of master then each
// media playlist (in render order). Identical input always yields the same
// digest, which is the manifest_sha256 acceptance metric.
func ManifestSHA256(master *RenderedPlaylist, media []*RenderedPlaylist) [32]byte {
	h := sha256.New()
	h.Write([]byte(master.Filename))
	h.Write([]byte{0})
	h.Write([]byte(master.Content))
	for _, mp := range media {
		h.Write([]byte(mp.Filename))
		h.Write([]byte{0})
		h.Write([]byte(mp.Content))
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum
}

// Verification captures the structural checks run against a rendered set.
type Verification struct {
	VariantCount   int
	SegmentsPer    map[string]int
	AllVOD         bool
	ConsistentSize bool
}

// Verify re-parses the rendered text and checks that every media playlist is
// closed VOD, carries the expected segment count and shares one size.
func Verify(master *RenderedPlaylist, media []*RenderedPlaylist) (*Verification, error) {
	v := &Verification{SegmentsPer: map[string]int{}, VariantCount: len(media)}
	expected := -1
	for _, mp := range media {
		decoded, listType, err := m3u8.DecodeFrom(strings.NewReader(mp.Content), true)
		if err != nil {
			return nil, clock.NewFault(clock.FaultInvalidInput, -1, "manifest", "decode %s: %v", mp.Filename, err)
		}
		if listType != m3u8.MEDIA {
			return nil, clock.NewFault(clock.FaultInvalidInput, -1, "manifest", "%s is not a media playlist", mp.Filename)
		}
		mediaPL, ok := decoded.(*m3u8.MediaPlaylist)
		if !ok {
			return nil, clock.NewFault(clock.FaultInvalidInput, -1, "manifest", "%s has wrong playlist type", mp.Filename)
		}
		count := mediaPL.Count()
		v.SegmentsPer[mp.Filename] = int(count)
		if !mediaPL.Closed {
			return nil, clock.NewFault(clock.FaultInvalidInput, -1, "manifest", "%s not closed", mp.Filename)
		}
		if mediaPL.MediaType != m3u8.VOD {
			return nil, clock.NewFault(clock.FaultInvalidInput, -1, "manifest", "%s not VOD", mp.Filename)
		}
		v.AllVOD = true
		if expected < 0 {
			expected = int(count)
		} else if expected != int(count) {
			return nil, clock.NewFault(clock.FaultInvalidInput, -1, "manifest",
				"%s has %d segments, expected %d", mp.Filename, count, expected)
		}
	}
	v.ConsistentSize = expected >= 0
	return v, nil
}
