// Package catalog writes the verified, aligned presentation to disk. The
// layout keeps one media playlist per rendition, an HLS master playlist and a
// slot index; missing segments remain explicit empty slots and never shift the
// slots that follow them.
package catalog

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/Eyevinn/hls-m3u8/m3u8"

	"relayforge/internal/align"
	"relayforge/internal/timebase"
)

// Options controls the output tree.
type Options struct {
	// Root is the absolute output directory (created if absent).
	Root string
	// GapPrefix is prepended to generated gap placeholders. It defaults to
	// "gap" and is always relative to the media playlist.
	GapPrefix string
	// SegmentPrefix is prepended to every copied segment URI. When the
	// catalog lives below the bundle root it is typically "../../".
	SegmentPrefix string
}

// entry is one file to write, in deterministic order.
type entry struct {
	rel  string
	body []byte
}

// Bundle is the result of catalog writing.
type Bundle struct {
	Root       string   `json:"root"`
	Files      []string `json:"files"`
	Digest     string   `json:"digest"`
	Playlists  int      `json:"playlists"`
	Segments   int      `json:"segments"`
	EmptySlots int      `json:"empty_slots"`
}

// Write emits the catalog. It is deterministic: identical input yields
// byte-identical files and the same Digest, so repeated demo runs can be
// compared without timestamps.
func Write(res *align.Result, opts Options) (*Bundle, error) {
	if res == nil {
		return nil, timebase.New(timebase.StageCatalog, "nil-result", "no alignment result")
	}
	if opts.Root == "" {
		return nil, timebase.New(timebase.StageCatalog, "root-empty", "output root is required")
	}
	rootAbs, err := filepath.Abs(opts.Root)
	if err != nil {
		return nil, timebase.Wrap(err, timebase.StageCatalog, "root-invalid", "resolve output root")
	}
	entries, err := buildEntries(res, opts)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(rootAbs, 0o755); err != nil {
		return nil, timebase.Wrap(err, timebase.StageCatalog, "mkdir", "create output root")
	}
	names := make([]string, 0, len(entries))
	h := sha256.New()
	for _, e := range entries {
		abs := filepath.Join(rootAbs, filepath.FromSlash(e.rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return nil, timebase.Wrap(err, timebase.StageCatalog, "mkdir", "create %s", e.rel)
		}
		if err := os.WriteFile(abs, e.body, 0o644); err != nil {
			return nil, timebase.Wrap(err, timebase.StageCatalog, "write", "write %s", e.rel)
		}
		names = append(names, e.rel)
		h.Write([]byte(e.rel))
		h.Write([]byte{0})
		h.Write(e.body)
		h.Write([]byte{0})
	}
	b := &Bundle{Root: rootAbs, Files: names, Digest: hex.EncodeToString(h.Sum(nil))}
	return b, nil
}

func buildEntries(res *align.Result, opts Options) ([]entry, error) {
	renditionIDs := append([]string(nil), res.Renditions...)
	sort.Strings(renditionIDs)
	var entries []entry
	var videoVariants, audioAlternatives []string
	for _, id := range renditionIDs {
		track := res.Tracks[id]
		body, err := mediaPlaylist(res, id, track, opts)
		if err != nil {
			return nil, err
		}
		rel := "media/" + sanitize(id) + ".m3u8"
		entries = append(entries, entry{rel: rel, body: body})
		if track == "audio" {
			audioAlternatives = append(audioAlternatives, rel)
		} else {
			videoVariants = append(videoVariants, rel)
		}
	}
	index, err := slotIndex(res)
	if err != nil {
		return nil, err
	}
	entries = append(entries, entry{rel: "index/slots.tsv", body: index})
	master := masterPlaylist(res, videoVariants, audioAlternatives)
	entries = append(entries, entry{rel: "master.m3u8", body: master})
	// Deterministic file ordering independent of map iteration.
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })
	return entries, nil
}

// mediaPlaylist renders one rendition's slots. A slot without a member is
// written as an EXT-X-GAP segment with the slot's own duration, preserving the
// timeline exactly.
func mediaPlaylist(res *align.Result, id, track string, opts Options) ([]byte, error) {
	if len(res.Groups) == 0 {
		return nil, timebase.New(timebase.StageCatalog, "no-groups",
			"rendition %q has no slots to write", id)
	}
	pl, err := m3u8.NewMediaPlaylist(0, uint(len(res.Groups)+1))
	if err != nil {
		return nil, timebase.Wrap(err, timebase.StageCatalog, "playlist-new", "rendition %q", id)
	}
	defer pl.ReleasePlaylist()
	pl.SetVersion(7) // EXT-X-GAP is defined from protocol version 7.
	pl.SetWritePrecision(9)
	pl.SegmentIndexing.NextMSNIndex = 0
	for _, g := range res.Groups {
		m, ok := g.Member(id)
		if !ok {
			seg := &m3u8.MediaSegment{
				SeqId: uint64(g.Index),
				URI:   gapURI(opts.GapPrefix, g.Index, track),
				// A gap represents the slot itself, so its duration is the
				// anchor's slot span, not a neighbour's segment length.
				Duration: timebase.Duration(g.End - g.Start).Seconds(),
				Title:    "gap",
				Gap:      true,
			}
			if err := pl.AppendSegment(seg); err != nil {
				return nil, timebase.Wrap(err, timebase.StageCatalog, "append-gap", "rendition %q slot %d", id, g.Index)
			}
			continue
		}
		seg := &m3u8.MediaSegment{
			SeqId:    uint64(g.Index),
			URI:      opts.SegmentPrefix + m.Segment.URI,
			Duration: m.Segment.Duration.Seconds(),
			Title:    "",
		}
		if m.Segment.Byterange != nil {
			seg.Limit = m.Segment.Byterange.Length
			seg.Offset = m.Segment.Byterange.Offset
		}
		if err := pl.AppendSegment(seg); err != nil {
			return nil, timebase.Wrap(err, timebase.StageCatalog, "append-segment", "rendition %q slot %d", id, g.Index)
		}
	}
	pl.Close()
	return append([]byte(nil), pl.Encode().Bytes()...), nil
}

// gapURI names a placeholder that is never expected to exist. The EXT-X-GAP
// tag on the same segment tells players to skip it instead of fetching it.
func gapURI(prefix string, index int, track string) string {
	if prefix == "" {
		prefix = "gap"
	}
	if track == "audio" {
		return fmt.Sprintf("%s/audio-%04d.m4a", prefix, index)
	}
	return fmt.Sprintf("%s/video-%04d.m4s", prefix, index)
}
