// Package source parses the input HLS index produced by the ingest side.
//
// It uses Eyevinn/hls-m3u8 for both master and media playlist parsing and
// performs two integrity checks on top:
//
//   - media sequence numbers must be consecutive (index gaps);
//   - every listed segment file must exist on disk (missing pages).
//
// Neither condition is repaired. A gap yields a fault record and a Segment
// with Missing=true so downstream modules keep the timeline position instead
// of silently renumbering the following segments.
package source

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"metaaudit/internal/fault"

	"github.com/Eyevinn/hls-m3u8/m3u8"
)

// Segment describes one index entry of one variant.
type Segment struct {
	Seq           int64
	URI           string // as written in the playlist
	Path          string // absolute local path
	Duration      float64
	Missing       bool
	Discontinuity bool // explicit EXT-X-DISCONTINUITY before this segment
}

// Variant is one rendition listed in the master playlist.
type Variant struct {
	ID        string // stable id: v0, v1, ... in playlist order
	Name      string
	Playlist  string // absolute path of the media playlist
	Bandwidth uint32
	Segments  []Segment
}

// Index is the parsed ingest package.
type Index struct {
	Root     string
	Master   string // absolute master playlist path
	Variants []Variant
	Faults   *fault.Log
}

// Load reads masterPath and every referenced media playlist.
func Load(masterPath string, faults *fault.Log) (*Index, error) {
	root, err := filepath.Abs(filepath.Dir(masterPath))
	if err != nil {
		return nil, err
	}
	masterAbs, err := filepath.Abs(masterPath)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(masterAbs)
	if err != nil {
		return nil, fmt.Errorf("source: open master: %w", err)
	}
	defer f.Close()
	pl, _, err := m3u8.DecodeFrom(f, true)
	if err != nil {
		return nil, fmt.Errorf("source: decode master: %w", err)
	}
	mp, ok := pl.(*m3u8.MasterPlaylist)
	if !ok {
		return nil, fmt.Errorf("source: %s is not a master playlist", masterPath)
	}
	if len(mp.Variants) < 2 {
		return nil, fmt.Errorf("source: master must list at least two variants, found %d", len(mp.Variants))
	}
	idx := &Index{Root: root, Master: masterAbs, Faults: faults}
	for vi, v := range mp.Variants {
		variantID := fmt.Sprintf("v%d", vi)
		plPath := filepath.Join(root, v.URI)
		segments, err := loadMedia(plPath, variantID, faults)
		if err != nil {
			return nil, err
		}
		idx.Variants = append(idx.Variants, Variant{
			ID:        variantID,
			Name:      v.URI,
			Playlist:  plPath,
			Bandwidth: v.Bandwidth,
			Segments:  segments,
		})
	}
	return idx, nil
}

// rawEntry is one enumerated index position, including gap markers.
type rawEntry struct {
	seq           int64
	uri           string
	duration      float64
	gap           bool
	discontinuity bool
}

// prescan reads the playlist text before library normalization, because
// hls-m3u8 renumbers segment SeqId as SeqNo+position and therefore erases the
// evidence of a skipped index page. Our ingest convention marks a missing
// page with the line "#GAP:<uri>" in place of the segment URI.
func prescan(plPath string) ([]rawEntry, error) {
	f, err := os.Open(plPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var (
		entries      []rawEntry
		nextSeq      int64
		seqKnown     bool
		pendingDisco bool
		pendingInf   bool
		pendingGap   bool
		pendingDur   float64
	)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"):
			v, err := strconv.ParseInt(strings.TrimPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("source: bad media sequence: %w", err)
			}
			nextSeq, seqKnown = v, true
		case line == "#EXT-X-DISCONTINUITY":
			pendingDisco = true
		case line == "#EXT-X-GAP":
			pendingGap = true
		case strings.HasPrefix(line, "#EXTINF"):
			pendingInf = true
			// "#EXTINF:2.000," -> 2.0
			val := strings.TrimPrefix(line, "#EXTINF:")
			if comma := strings.IndexByte(val, ','); comma >= 0 {
				val = val[:comma]
			}
			d, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
			if err != nil {
				return nil, fmt.Errorf("source: bad EXTINF duration %q: %w", line, err)
			}
			pendingDur = d
		case strings.HasPrefix(line, "#GAP:"):
			if !seqKnown {
				return nil, fmt.Errorf("source: %s uses GAP without MEDIA-SEQUENCE", plPath)
			}
			entries = append(entries, rawEntry{
				seq: nextSeq, uri: strings.TrimPrefix(line, "#GAP:"),
				duration: pendingDur, gap: true, discontinuity: pendingDisco,
			})
			nextSeq++
			pendingDisco, pendingInf, pendingGap, pendingDur = false, false, false, 0
		case line != "" && !strings.HasPrefix(line, "#") && pendingInf:
			if !seqKnown {
				return nil, fmt.Errorf("source: %s lists segments without MEDIA-SEQUENCE", plPath)
			}
			entries = append(entries, rawEntry{
				seq: nextSeq, uri: line, duration: pendingDur,
				gap: pendingGap, discontinuity: pendingDisco,
			})
			nextSeq++
			pendingDisco, pendingInf, pendingGap, pendingDur = false, false, false, 0
		}
	}
	return entries, sc.Err()
}

func loadMedia(plPath, variantID string, faults *fault.Log) ([]Segment, error) {
	entries, err := prescan(plPath)
	if err != nil {
		return nil, err
	}
	// Validate the playlist through the Eyevinn library as well, so a
	// structurally invalid manifest is rejected rather than trusted solely
	// from our line scan.
	f, err := os.Open(plPath)
	if err != nil {
		return nil, fmt.Errorf("source: open media playlist %s: %w", plPath, err)
	}
	pl, _, err := m3u8.DecodeFrom(f, true)
	f.Close()
	if err != nil {
		return nil, fmt.Errorf("source: decode media playlist %s: %w", plPath, err)
	}
	if _, ok := pl.(*m3u8.MediaPlaylist); !ok {
		return nil, fmt.Errorf("source: %s is not a media playlist", plPath)
	}
	dir := filepath.Dir(plPath)
	var out []Segment
	for _, e := range entries {
		path := filepath.Join(dir, e.uri)
		if e.gap {
			faults.Add(fault.Record{
				Code: fault.CodeIndexGap, Severity: fault.SeverityRecovered,
				Variant: variantID, Seq: e.seq, ByteOffset: -1, Ticks: -1,
				Stage: "source",
				Msg:   fmt.Sprintf("index page %d missing: %s marked EXT-X-GAP", e.seq, e.uri),
			})
			out = append(out, Segment{
				Seq: e.seq, URI: e.uri, Path: path, Duration: e.duration,
				Missing: true, Discontinuity: e.discontinuity,
			})
			continue
		}
		missing := false
		if _, err := os.Stat(path); err != nil {
			missing = true
			faults.Add(fault.Record{
				Code: fault.CodeIndexGap, Severity: fault.SeverityRecovered,
				Variant: variantID, Seq: e.seq, ByteOffset: -1, Ticks: -1,
				Stage: "source",
				Msg:   fmt.Sprintf("segment %s referenced but missing on disk: %v", e.uri, err),
			})
		}
		out = append(out, Segment{
			Seq: e.seq, URI: e.uri, Path: path, Duration: e.duration,
			Missing: missing, Discontinuity: e.discontinuity,
		})
	}
	return out, nil
}
