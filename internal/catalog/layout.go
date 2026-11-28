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

// masterPlaylist builds the HLS multivariant playlist. URIs in the master are
// relative to the master's own directory, which is also the catalog root.
func masterPlaylist(videoVariants, audioAlternatives []string) []byte {
	mp := m3u8.NewMasterPlaylist()
	mp.SetVersion(4)
	mp.SetWritePrecision(9)
	group := "aud"
	for i, rel := range videoVariants {
		id := strings.TrimSuffix(strings.TrimPrefix(rel, "media/"), ".m3u8")
		params := m3u8.VariantParams{
			Codecs:     "avc1.4d401f,mp4a.40.2",
			Resolution: resolutionFor(id),
		}
		if len(audioAlternatives) > 0 {
			params.Audio = group
		}
		// Bandwidth must be distinct per variant; derive it from the sorted
		// index so the master is stable across runs.
		params.Bandwidth = uint32(400000 * (i + 1))
		mp.Append(rel, nil, params)
	}
	for _, rel := range audioAlternatives {
		id := strings.TrimSuffix(strings.TrimPrefix(rel, "media/"), ".m3u8")
		alt := &m3u8.Alternative{
			Type:    "AUDIO",
			GroupId: group,
			Name:    id,
			URI:     rel,
			Default: true,
		}
		// MasterPlaylist exposes alternatives through VariantParams, so audio
		// renditions are attached to the first variant; GetAllAlternatives
		// de-duplicates the rest.
		if len(videoVariants) > 0 {
			mp.Variants[0].Alternatives = append(mp.Variants[0].Alternatives, alt)
		} else {
			mp.Append("", nil, m3u8.VariantParams{Alternatives: []*m3u8.Alternative{alt}})
		}
	}
	out := mp.Encode().Bytes()
	return append([]byte(nil), out...)
}

func resolutionFor(id string) string {
	up := strings.ToUpper(id)
	switch {
	case strings.Contains(up, "2160"):
		return "3840x2160"
	case strings.Contains(up, "1080"):
		return "1920x1080"
	case strings.Contains(up, "720"):
		return "1280x720"
	case strings.Contains(up, "480"):
		return "854x480"
	case strings.Contains(up, "360"):
		return "640x360"
	}
	return "1280x720"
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
