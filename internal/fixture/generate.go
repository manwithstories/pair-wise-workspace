// Package fixture generates the self-contained demo ingest package.
//
// Nothing is fetched externally: the master playlist, per-variant media
// playlists and every .seg container are synthesized on demand with the
// segfile/metadata conventions. Faults are produced in code at deterministic
// positions:
//
//   - tail:        the last segment of one variant is truncated mid-frame;
//   - crc:         one known filler byte of one segment is flipped so the
//     whole-file CRC fails at an exact byte offset;
//   - index-gap:   one media playlist carries an EXT-X-GAP placeholder;
//   - pts-reset:   one segment's frame PTS jumps backwards.
package fixture

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"metaaudit/internal/segfile"
)

// Fault names accepted on the command line.
const (
	FaultTail     = "tail"
	FaultCRC      = "crc"
	FaultIndexGap = "index-gap"
	FaultPTSReset = "pts-reset"
)

// Spec configures a generated package.
type Spec struct {
	Root        string
	Variants    int
	Segments    int // segments per variant
	Faults      map[string]bool
	SegmentTick int64 // nominal segment duration in 90 kHz ticks
}

// DefaultSegmentTick is a 2-second segment (2 * 90000).
const DefaultSegmentTick int64 = 180000

// MasterPath returns the generated master playlist location.
func MasterPath(root string) string { return filepath.Join(root, "master.m3u8") }

// Generate writes the full package described by spec.
func Generate(spec Spec) error {
	if spec.Variants < 2 {
		return fmt.Errorf("fixture: need at least two variants, got %d", spec.Variants)
	}
	if spec.Segments <= 0 {
		spec.Segments = 6
	}
	if spec.SegmentTick <= 0 {
		spec.SegmentTick = DefaultSegmentTick
	}
	if err := os.MkdirAll(spec.Root, 0o755); err != nil {
		return fmt.Errorf("fixture: mkdir root: %w", err)
	}

	var variantURIs []string
	for vi := 0; vi < spec.Variants; vi++ {
		vid := fmt.Sprintf("v%d", vi)
		dir := filepath.Join(spec.Root, vid)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		uri, err := writeVariant(dir, vid, vi, spec)
		if err != nil {
			return err
		}
		variantURIs = append(variantURIs, uri)
	}
	return writeMaster(spec.Root, variantURIs)
}

func writeVariant(dir, vid string, vi int, spec Spec) (string, error) {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:6\n#EXT-X-PLAYLIST-TYPE:VOD\n")
	b.WriteString("#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:0\n")
	duration := float64(spec.SegmentTick) / 90000

	gapSeq := -1
	if spec.Faults[FaultIndexGap] && vi == 1 && spec.Segments > 2 {
		gapSeq = spec.Segments / 2 // deterministic middle-page gap on v1
	}
	for seq := 0; seq < spec.Segments; seq++ {
		if seq == gapSeq {
			fmt.Fprintf(&b, "#EXTINF:%.3f,\n#EXT-X-GAP\nmissing-seg%d.seg\n", duration, seq)
			continue
		}
		frames := buildFrames(vi, seq, spec)
		data, err := segfile.Encode(frames)
		if err != nil {
			return "", err
		}
		data = injectFaults(data, vi, seq, spec)
		name := fmt.Sprintf("seg%d.seg", seq)
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "#EXTINF:%.3f,\n%s\n", duration, name)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	plPath := filepath.Join(dir, "index.m3u8")
	if err := os.WriteFile(plPath, []byte(b.String()), 0o644); err != nil {
		return "", err
	}
	return filepath.Join(vid, "index.m3u8"), nil
}

// buildFrames synthesizes a deterministic mix of timed metadata frames.
func buildFrames(vi, seq int, spec Spec) []segfile.Frame {
	base := int64(seq) * spec.SegmentTick
	cue := fmt.Sprintf("00:%02d:%02d.000 --> 00:%02d:%02d.000\nvariant-%d cue %d",
		seq*2, 0, seq*2+1, 30, vi, seq)
	frames := []segfile.Frame{
		{Tag: segfile.TagVTT, PTS: base + 90000, Payload: []byte(cue)},
		{Tag: segfile.TagCHAP, PTS: base + 45000,
			Payload: []byte(fmt.Sprintf("00:%02d:00.000 --> 00:%02d:02.000\nChapter %d",
				seq*2, seq*2, seq))},
		{Tag: segfile.TagID3, PTS: base + 10000, Payload: []byte("TIT2=news-bulletin")},
		{Tag: segfile.TagEMSG, PTS: base + 20000, Payload: []byte("scheme=urn:scte:35;id=cue")},
		{Tag: segfile.TagSEI, PTS: base + 30000, Payload: []byte("pic-timing")},
		{Tag: segfile.TagFILL, PTS: base, Payload: segfile.MakeFiller(
			uint64(vi*1000+seq), 96)},
	}
	// pts-reset on v0 at the penultimate segment: every frame jumps
	// backwards by two full segment durations, clearly before the prior
	// segment, then keep the (now low) timestamps in ascending order.
	reset := spec.Faults[FaultPTSReset] && vi == 0 && seq == spec.Segments-2
	if reset {
		for i := range frames {
			frames[i].PTS = base - 2*spec.SegmentTick + int64(i)*1000
		}
	}
	// Container convention: frames are stored in ascending PTS order, which
	// makes per-frame monotonic checks meaningful.
	sort.SliceStable(frames, func(i, j int) bool { return frames[i].PTS < frames[j].PTS })
	return frames
}

// injectFaults applies byte-level faults at deterministic positions.
func injectFaults(data []byte, vi, seq int, spec Spec) []byte {
	// crc on v0, sequence 1: flip a filler payload byte.
	if spec.Faults[FaultCRC] && vi == 0 && seq == 1 {
		out := append([]byte(nil), data...)
		// First frame payload region: header after magic, after its payload.
		off := len(segfile.Magic) + segfile.FrameHeaderLen + 40
		if off < len(out)-4 {
			out[off] ^= 0x5A
		}
		return out
	}
	// tail on the last variant, last segment: truncate inside the last frame.
	if spec.Faults[FaultTail] && vi == spec.Variants-1 && seq == spec.Segments-1 {
		cut := len(data) - 12
		if cut > len(segfile.Magic) {
			return append([]byte(nil), data[:cut]...)
		}
	}
	return data
}

// writeMaster renders the master playlist with plain text so variant order
// is fixed and bandwidths are deterministic.
func writeMaster(root string, variantURIs []string) error {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:6\n#EXT-X-INDEPENDENT-SEGMENTS\n")
	for i, uri := range variantURIs {
		bw := 500000 * (i + 1)
		fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d,CODECS=\"mp4a.40.2\"\n%s\n", bw, uri)
	}
	return os.WriteFile(filepath.Join(root, "master.m3u8"), []byte(b.String()), 0o644)
}
