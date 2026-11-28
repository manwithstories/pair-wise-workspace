package fixture

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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

// buildSubtitles writes a well-formed WEBVTT file with dense cues per segment
// and one cue straddling a boundary, which must land in the segment where it
// starts.
func buildSubtitles(cfg Config, rng *rand.Rand) []byte {
	var b bytes.Buffer
	b.WriteString("WEBVTT\n\nNOTE generated archival subtitles\n\n")
	step := cfg.SegmentTicks / cuesPerSegment
	seq := 1
	for i := 0; i < cfg.Segments; i++ {
		for c := 0; c < cuesPerSegment; c++ {
			start := clock.Ticks(int64(i)*cfg.SegmentTicks + int64(c)*step)
			end := start + clock.Ticks(step-1)
			fmt.Fprintf(&b, "%d\n%s --> %s\nReel %d cue %d.%02d\n\n", seq,
				formatVTT(start), formatVTT(end), i, c/10, c%10)
			seq++
		}
	}
	// A cross-boundary cue starting at the midpoint of segment 3.
	start := clock.Ticks(3*cfg.SegmentTicks + cfg.SegmentTicks/2)
	fmt.Fprintf(&b, "cross\n%s --> %s\nBoundary cue\n\n", formatVTT(start), formatVTT(start+clock.Ticks(cfg.SegmentTicks)))
	_ = rng
	return b.Bytes()
}

// truncateSubtitle cuts the file in the middle of the final cue's timing line,
// which cannot be repaired by skipping trailing whitespace. The parser reports
// a recoverable truncation at that byte and retains every earlier cue.
func truncateSubtitle(data []byte) ([]byte, int64) {
	marker := []byte(" --> ")
	idx := bytes.LastIndex(data, marker)
	if idx < 0 {
		return data, 0
	}
	cut := idx + 2 // inside the arrow
	return data[:cut], int64(cut)
}

func formatVTT(ticks clock.Ticks) string {
	ms := int64(ticks) / (clock.Timescale / 1000)
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3600000, (ms/60000)%60, (ms/1000)%60, ms%1000)
}

// buildID3 writes an ID3v2.3 tag carrying archival timing frames. The tag sits
// at the midpoint of the timeline so it lands in the middle representation's
// eighth segment.
func buildID3(cfg Config) []byte {
	var out []byte
	perMS := clock.Timescale / 1000
	durMS := int64(cfg.SegmentTicks) / perMS
	for i := 0; i < cfg.Segments; i++ {
		var body []byte
		addFrame := func(id, text string) {
			frame := make([]byte, 10)
			copy(frame, id)
			binary.BigEndian.PutUint32(frame[4:8], uint32(len(text)+1))
			frame = append(frame, 0)
			frame = append(frame, text...)
			body = append(body, frame...)
		}
		startMS := int64(i) * durMS
		addFrame("TXXX", "ARCHIVE_TS_MS\x00"+strconv.FormatInt(startMS, 10))
		addFrame("TXXX", "ARCHIVE_DUR_MS\x00"+strconv.FormatInt(durMS, 10))
		addFrame("TIT2", fmt.Sprintf("Archive reel 37 chapter %02d", i))
		header := []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 0}
		putSyncsafe(header[6:], len(body))
		out = append(out, header...)
		out = append(out, body...)
	}
	return out
}

func putSyncsafe(b []byte, v int) {
	b[0] = byte(v>>21) & 0x7f
	b[1] = byte(v>>14) & 0x7f
	b[2] = byte(v>>7) & 0x7f
	b[3] = byte(v) & 0x7f
}

// buildEmsgTrack emits one emsg per segment and, when damaged, one emsg whose
// declared length runs past the end of the file.
func buildEmsgTrack(cfg Config) ([]byte, bool) {
	var out bytes.Buffer
	for i := 0; i < cfg.Segments; i++ {
		base := uint32(i) * uint32(cfg.SegmentTicks)
		half := uint32(cfg.SegmentTicks / 2)
		out.Write(buildEmsgBox(uint32(clock.Timescale), base, half, "urn:arch:chapter", fmt.Sprintf("ch-%02d", i), []byte("chapter")))
		out.Write(buildEmsgBox(uint32(clock.Timescale), base+half, half, "urn:arch:ad", fmt.Sprintf("ad-%02d", i), []byte("ad")))
	}
	if !cfg.Damage.EmsgOutOfRange {
		return out.Bytes(), false
	}
	box := buildEmsgBox(uint32(clock.Timescale), uint32(cfg.Segments*int(cfg.SegmentTicks)), 0, "urn:arch:chapter", "beyond", nil)
	// Claim a size far larger than the bytes present: out-of-range on read.
	binary.BigEndian.PutUint32(box[0:4], 1<<20)
	out.Write(box)
	return out.Bytes(), true
}

func buildEmsgBox(timescale, start, dur uint32, scheme, value string, data []byte) []byte {
	payload := make([]byte, 0, 64)
	payload = append(payload, 0, 0, 0, 0)
	payload = append(payload, scheme...)
	payload = append(payload, 0)
	payload = append(payload, value...)
	payload = append(payload, 0)
	var nums [16]byte
	binary.BigEndian.PutUint32(nums[0:4], timescale)
	binary.BigEndian.PutUint32(nums[4:8], start)
	binary.BigEndian.PutUint32(nums[8:12], dur)
	binary.BigEndian.PutUint32(nums[12:16], 1)
	payload = append(payload, nums[:]...)
	payload = append(payload, data...)
	box := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint32(box[0:4], uint32(8+len(payload)))
	copy(box[4:8], "emsg")
	return append(box, payload...)
}

// buildSEITrack emits an Annex B stream with one SEI per segment and, when
// damaged, a NAL whose SEI length field exceeds the NAL body.
func buildSEITrack(cfg Config) ([]byte, bool) {
	var out bytes.Buffer
	for i := 0; i < cfg.Segments; i++ {
		halfTicks := cfg.SegmentTicks / 2
		startNanos := uint64(i) * uint64(cfg.SegmentTicks) * 1e9 / uint64(clock.Timescale)
		durNanos := uint64(halfTicks) * 1e9 / uint64(clock.Timescale)
		out.Write(buildSEINAL(archiveSEIUUID, startNanos, durNanos, fmt.Sprintf("chapter=%d", i)))
		out.Write(buildSEINAL(archiveSEIUUID, startNanos+durNanos, durNanos, fmt.Sprintf("marker=%d", i)))
	}
	if !cfg.Damage.SEIOverrun {
		return out.Bytes(), false
	}
	// A SEI NAL declaring 0x7F payload bytes while only a few follow.
	out.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x06, 0x05, 0x7F, 0x00, 0x01})
	return out.Bytes(), true
}

// buildSEINAL builds a 4-byte-start-code H.264 SEI NAL carrying one
// user-data-unregistered message with the archive UUID.
func buildSEINAL(uuid []byte, startNanos, durNanos uint64, payload string) []byte {
	msg := make([]byte, 0, 32+len(payload))
	msg = append(msg, uuid...)
	var nums [16]byte
	binary.BigEndian.PutUint64(nums[0:8], startNanos)
	binary.BigEndian.PutUint64(nums[8:16], durNanos)
	msg = append(msg, nums[:]...)
	msg = append(msg, payload...)
	escaped := escapeRBSP(msg)
	nal := []byte{0x00, 0x00, 0x00, 0x01, 0x06, 0x05, byte(len(msg))}
	nal = append(nal, escaped...)
	nal = append(nal, 0x80)
	return nal
}

func escapeRBSP(b []byte) []byte {
	out := make([]byte, 0, len(b))
	zeros := 0
	for _, c := range b {
		if zeros >= 2 && c <= 0x03 {
			out = append(out, 0x03)
			zeros = 0
		}
		out = append(out, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

// buildOverflowID3 emits an ID3 tag whose declared millisecond offset cannot
// be represented in ticks, exercising the cross-module overflow path.
func buildOverflowID3() []byte {
	var body []byte
	frame := make([]byte, 10)
	copy(frame, "TXXX")
	text := "ARCHIVE_TS_MS\x00" + "99999999999999999999"
	binary.BigEndian.PutUint32(frame[4:8], uint32(len(text)+1))
	frame = append(frame, 0)
	frame = append(frame, text...)
	body = append(body, frame...)
	header := []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 0}
	putSyncsafe(header[6:], len(body))
	return append(header, body...)
}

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
