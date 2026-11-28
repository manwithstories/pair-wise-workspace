package fixture

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"archivist/internal/clock"
	"archivist/internal/ingest"
	"archivist/internal/model"
)

// Default geometry: three renditions, each with 12 canonical segments of 5 s,
// i.e. 36 rendition fragments in total across the three representations.
const (
	DefaultSegments     = 12
	DefaultSegmentTicks = 5 * clock.Timescale
	renditionCount      = 3
)

// archiveSEIUUID mirrors ingest's user-data identifier for SEI messages.
var archiveSEIUUID = []byte{
	0x8f, 0x2a, 0x11, 0x03, 0x9d, 0x4c, 0x4f, 0x2e,
	0xa1, 0x76, 0x3c, 0x5b, 0x00, 0x01, 0x42, 0x37,
}

var renditions = []ingest.Representation{
	{ID: "r0", Name: "540p", Bandwidth: 1200000, Width: 960, Height: 540, Codecs: "avc1.4d401f"},
	{ID: "r1", Name: "720p", Bandwidth: 2800000, Width: 1280, Height: 720, Codecs: "avc1.4d401f"},
	{ID: "r2", Name: "1080p", Bandwidth: 5400000, Width: 1920, Height: 1080, Codecs: "hvc1.1.6.L123.90"},
}

// ParseDamage maps the CLI value ("all", "none", or a comma list) to a set.
func ParseDamage(s string) (Damage, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	switch s {
	case "", "none":
		return None(), nil
	case "all":
		return AllDamage(), nil
	}
	var d Damage
	for _, part := range strings.Split(s, ",") {
		switch strings.TrimSpace(part) {
		case "truncated-subtitle", "subtitle":
			d.TruncatedSubtitle = true
		case "emsg-out-of-range", "emsg":
			d.EmsgOutOfRange = true
		case "sei-overrun", "sei":
			d.SEIOverrun = true
		case "expired-index", "expired":
			d.ExpiredIndex = true
		case "time-overflow":
			d.TimeOverflow = true
		case "source-digest":
			d.SourceDigestRift = true
		case "":
		default:
			return d, fmt.Errorf("unknown damage class %q", part)
		}
	}
	return d, nil
}

// Generate writes the fixture tree to cfg.Out and returns its summary. It is
// deterministic for a given seed and damage set.
func Generate(cfg Config) (Generated, error) {
	var g Generated
	if cfg.Out == "" {
		return g, fmt.Errorf("fixture: output directory required")
	}
	if cfg.Segments <= 0 {
		cfg.Segments = DefaultSegments
	}
	if cfg.SegmentTicks <= 0 {
		cfg.SegmentTicks = DefaultSegmentTicks
	}
	if err := os.MkdirAll(cfg.Out, 0o755); err != nil {
		return g, err
	}
	rng := rand.New(rand.NewSource(cfg.Seed))
	_ = rng

	g.Root = cfg.Out
	written := map[string][]byte{}
	add := func(rel string, data []byte) {
		written[rel] = data
	}

	// Subtitle track with one cue per segment plus a mid-segment cue.
	subs := buildSubtitles(cfg, rng)
	if cfg.Damage.TruncatedSubtitle {
		subs, _ = truncateSubtitle(subs)
		g.Injected = append(g.Injected, "truncated-subtitle")
	}
	add("subs/main.vtt", subs)
	add("subs/main.srt", buildSRT(cfg))

	// ID3 track carries one tag per segment.
	add("meta/id3.bin", buildID3(cfg))

	// emsg track with one event per segment, plus an out-of-range event.
	emsgData, emsgInjected := buildEmsgTrack(cfg)
	if emsgInjected {
		g.Injected = append(g.Injected, "emsg-out-of-range")
	}
	add("meta/emsg.bin", emsgData)

	// SEI track: H.264 for the first representation, H.265 for the third.
	seiData, seiInjected := buildSEITrack(cfg)
	if seiInjected {
		g.Injected = append(g.Injected, "sei-overrun")
	}
	add("meta/sei.bin", seiData)

	if cfg.Damage.TimeOverflow {
		add("meta/overflow.bin", buildOverflowID3())
		g.Injected = append(g.Injected, "time-overflow")
	}

	// Manifest describes every source and the canonical geometry.
	m := ingest.Manifest{
		Representations: renditions,
		Segments:        cfg.Segments,
		SegmentTicks:    cfg.SegmentTicks,
		Timescale:       clock.Timescale,
	}
	m.Files = []ingest.ManifestFile{
		{Rel: "subs/main.vtt", Track: ingest.TrackSubtitles, Type: model.TypeSubtitle},
		{Rel: "subs/main.srt", Track: ingest.TrackSubtitlesSRT, Type: model.TypeSubtitle},
		{Rel: "meta/id3.bin", Track: ingest.TrackID3, Type: model.TypeID3},
		{Rel: "meta/emsg.bin", Track: ingest.TrackEmsg, Type: model.TypeEmsg},
		{Rel: "meta/sei.bin", Track: ingest.TrackSEI, Type: model.TypeSEI, Codec: "h264"},
	}
	if cfg.Damage.TimeOverflow {
		m.Files = append(m.Files, ingest.ManifestFile{Rel: "meta/overflow.bin", Track: ingest.TrackID3, Type: model.TypeID3})
	}
	manifestBytes, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return g, err
	}
	add("manifest.json", append(manifestBytes, '\n'))

	// Write the tree in sorted order for reproducible directory listing.
	names := make([]string, 0, len(written))
	for name := range written {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		path := filepath.Join(cfg.Out, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return g, err
		}
		if err := os.WriteFile(path, written[name], 0o644); err != nil {
			return g, err
		}
		g.Files = append(g.Files, name)
	}
	// The source digest covers exactly the manifest-declared sources, in the
	// same sorted order and framing as the ingest scanner.
	sortedFiles := append([]ingest.ManifestFile(nil), m.Files...)
	sort.Slice(sortedFiles, func(i, j int) bool { return sortedFiles[i].Rel < sortedFiles[j].Rel })
	sum := newSourceDigest()
	for _, mf := range sortedFiles {
		sum.add(mf.Rel, written[mf.Rel])
	}
	g.SourceDigest = sum.hex()

	if cfg.Damage.ExpiredIndex {
		if err := writeExpiredIndex(cfg.Out, g.SourceDigest); err != nil {
			return g, err
		}
		g.Injected = append(g.Injected, "expired-index")
	}
	if cfg.Damage.SourceDigestRift {
		// Record a stale "expected" digest so verification can show a
		// cross-module digest mismatch.
		stale := newSourceDigest()
		stale.add("manifest.json", manifestBytes)
		meta := map[string]string{"expected_source_digest": stale.hex(), "actual_source_digest": g.SourceDigest}
		data, _ := json.MarshalIndent(meta, "", "  ")
		if err := os.WriteFile(filepath.Join(cfg.Out, "digest-expectation.json"), append(data, '\n'), 0o644); err != nil {
			return g, err
		}
		g.Files = append(g.Files, "digest-expectation.json")
		g.Injected = append(g.Injected, "source-digest")
	}
	g.SegmentCount = cfg.Segments * renditionCount
	return g, nil
}

// newSourceDigest accumulates a deterministic digest over rel, length and
// content, mirroring ingest.Scan's framing.
func newSourceDigest() *sourceDigest { return &sourceDigest{} }

type sourceDigest struct{ buf bytes.Buffer }

func (d *sourceDigest) add(rel string, data []byte) {
	fmt.Fprintf(&d.buf, "%08x%s\x00%016x\x00%x", len(rel), rel, len(data), sha256Bytes(data))
}

func (d *sourceDigest) hex() string { return "sha256:" + sha256HexString(d.buf.Bytes()) }

// cuesPerSegment is the subtitle cue density. It is intentionally high so the
// 12-segment fixture yields enough archival events to exercise multi-chunk
// checkpointing at the acceptance chunk size.
const cuesPerSegment = 40

// writeExpiredIndex creates a stale index pointing at a different source
// digest and an unknown version so the recovery path rebuilds from source.
func writeExpiredIndex(root, actual string) error {
	dir := filepath.Join(root, "stale-index")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	state := map[string]any{
		"version":          0,
		"source_digest":    "sha256:expired000000000000000000000000000000000000000000000000000000000000",
		"chunk_events":     256,
		"committed_chunks": 99,
		"total_events":     12345,
		"event_digest":     "expired",
		"complete":         true,
	}
	data, _ := json.MarshalIndent(state, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "state.json"), append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "README"), []byte("expired index for "+actual+"\n"), 0o644)
}

// sha256Bytes and sha256HexString keep the fixture digest framing identical to
// the ingest scanner's.
func sha256Bytes(b []byte) []byte {
	h := sha256.Sum256(b)
	return h[:]
}

func sha256HexString(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// InstallExpiredIndex writes an expired checkpoint and index under work so the
// recovery path can be demonstrated: the recorded source digest does not match
// the fixture and the recorded version is unknown. Open must discard it and
// rebuild from source rather than trusting stale state.
func InstallExpiredIndex(work, sourceDigest string) error {
	dir := filepath.Join(work, "index")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	state := map[string]any{
		"version":          0,
		"source_digest":    sourceDigest,
		"chunk_events":     256,
		"committed_chunks": 7,
		"total_events":     999999,
		"event_digest":     "expired",
		"complete":         true,
	}
	data, _ := json.MarshalIndent(state, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "state.json"), append(data, '\n'), 0o644); err != nil {
		return err
	}
	// A chunk body with no checksum: even if state were trusted it could not
	// be replayed.
	chunk := map[string]any{"version": 0, "seq": 0, "events": []string{"stale"}}
	body, _ := json.Marshal(chunk)
	return os.WriteFile(filepath.Join(dir, "chunk-000000.json"), body, 0o644)
}

// buildSRT emits a SubRip caption track alongside the WebVTT track to exercise
// the comma-fraction parser in the full pipeline.
func buildSRT(cfg Config) []byte {
	var b bytes.Buffer
	for i := 0; i < cfg.Segments; i++ {
		start := clock.Ticks(int64(i) * cfg.SegmentTicks)
		end := start + clock.Ticks(cfg.SegmentTicks/2)
		fmt.Fprintf(&b, "%d\n%s --> %s\nSRT cue %d\n\n", i+1, formatSRT(start), formatSRT(end), i)
	}
	return b.Bytes()
}

func formatSRT(ticks clock.Ticks) string {
	return strings.Replace(formatVTT(ticks), ".", ",", 1)
}
