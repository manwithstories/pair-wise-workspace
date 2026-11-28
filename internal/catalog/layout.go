package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/Eyevinn/hls-m3u8/m3u8"

	"relayforge/internal/align"
)

// masterPlaylist builds the HLS multivariant playlist from the original
// rendition metadata (bandwidth, codecs, resolution). URIs are relative to the
// master, which sits at the catalog root alongside media/.
func masterPlaylist(res *align.Result, videoVariants, audioAlternatives []string) []byte {
	mp := m3u8.NewMasterPlaylist()
	mp.SetVersion(7)
	mp.SetWritePrecision(3)
	group := "aud"
	for _, rel := range videoVariants {
		id := strings.TrimSuffix(strings.TrimPrefix(rel, "media/"), ".m3u8")
		params := m3u8.VariantParams{
			Codecs:          res.Codecs[id],
			Resolution:      res.Resolutions[id],
			StableVariantId: id,
		}
		if params.Codecs == "" {
			params.Codecs = "avc1.4d401f"
		}
		params.Bandwidth = uint32(res.Bandwidths[id])
		if params.Bandwidth == 0 {
			params.Bandwidth = 400000
		}
		if len(audioAlternatives) > 0 {
			params.Audio = group
		}
		mp.Append(rel, nil, params)
	}
	for _, rel := range audioAlternatives {
		id := strings.TrimSuffix(strings.TrimPrefix(rel, "media/"), ".m3u8")
		alt := &m3u8.Alternative{
			Type:              "AUDIO",
			GroupId:           group,
			Name:              id,
			URI:               rel,
			Default:           true,
			StableRenditionId: id,
		}
		if lang := res.Languages[id]; lang != "" {
			alt.Language = lang
		}
		if len(videoVariants) > 0 {
			mp.Variants[0].Alternatives = append(mp.Variants[0].Alternatives, alt)
		}
	}
	out := mp.Encode().Bytes()
	return append([]byte(nil), out...)
}

// slotIndex is a machine-readable table of every slot and member. It records
// the gap and misalignment state so verification can be done with diff/awk.
func slotIndex(res *align.Result) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("# slot\tstart_ns\tduration_ns\trendition\ttrack\tsegment\turi\toffset_ns\tstate\n")
	for _, g := range res.Groups {
		for _, id := range res.Renditions {
			m, ok := g.Member(id)
			if !ok {
				fmt.Fprintf(&b, "%d\t%d\t%d\t%s\t%s\t-\t-\t-\tgap\n",
					g.Index, int64(g.Start), int64(g.End-g.Start), id, res.Tracks[id])
				continue
			}
			state := "ok"
			if m.Misaligned {
				state = "misaligned"
			}
			fmt.Fprintf(&b, "%d\t%d\t%d\t%s\t%s\t%d\t%s\t%d\t%s\n",
				g.Index, int64(g.Start), int64(g.End-g.Start), id, res.Tracks[id],
				m.Segment.Number, m.Segment.URI, int64(m.Offset), state)
		}
	}
	return b.Bytes(), nil
}

func sanitize(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "rendition"
	}
	return b.String()
}

// HashFile returns the SHA-256 of a file, used to prove repeated runs are
// byte-identical.
func HashFile(abs string) (string, error) {
	f, err := os.Open(abs)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// CountSegments sums the non-gap segments across the catalog.
func CountSegments(res *align.Result) (segments, gaps int) {
	for _, g := range res.Groups {
		segments += len(g.Members)
		for _, id := range res.Renditions {
			if _, ok := g.Member(id); !ok {
				gaps++
			}
		}
	}
	return segments, gaps
}

func itoa(n int) string { return strconv.Itoa(n) }
