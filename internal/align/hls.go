package align

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	m3u8 "github.com/Eyevinn/hls-m3u8/m3u8"

	"archivist/internal/clock"
	"archivist/internal/diag"
	"archivist/internal/ingest"
	"archivist/internal/model"
)

// Playlist and manifest file names inside the output directory.
const (
	MasterFile   = "master.m3u8"
	SubtitleFile = "subs.m3u8"
	AuditFile    = "segments.json"
)

// ManifestSpec is everything needed to emit the HLS manifests and audit list.
type ManifestSpec struct {
	OutputDir       string
	Segments        []Segment
	Representations []ingest.Representation
	Subtitles       []model.Event
	Metadata        []Assignment
	SubtitleEvents  []Assignment
	SourceDigest    string
}

// ManifestResult reports the files written and the audit digest.
type ManifestResult struct {
	Files        []string
	SegmentCount int
	SubtitleSegs int
	SHA256       string
}

// mediaURI builds the per-representation media playlist name.
func mediaURI(id string) string { return id + ".m3u8" }

func segmentURI(repID string, idx int) string {
	return fmt.Sprintf("%s/seg-%03d.ts", repID, idx)
}

func subtitleSegmentURI(idx int) string {
	return fmt.Sprintf("subs/seg-%03d.vtt", idx)
}

// WriteManifests emits the master playlist, one media playlist per
// representation, a subtitle playlist and the audit fragment list. Every
// playlist uses the same canonical integer boundaries, so the boundary
// deviation between representations is exactly zero by construction.
func WriteManifests(spec ManifestSpec) (ManifestResult, error) {
	var res ManifestResult
	if len(spec.Segments) == 0 {
		return res, fmt.Errorf("%w: no segments", diag.ErrInvalid)
	}
	if len(spec.Representations) == 0 {
		return res, fmt.Errorf("%w: no representations", diag.ErrInvalid)
	}
	if spec.OutputDir == "" {
		return res, fmt.Errorf("%w: empty output dir", diag.ErrInvalid)
	}
	if err := os.MkdirAll(spec.OutputDir, 0o755); err != nil {
		return res, err
	}

	master := m3u8.NewMasterPlaylist()
	master.SetVersion(6)

	subAlt := &m3u8.Alternative{
		Type:     "SUBTITLES",
		GroupId:  "subs",
		Name:     "Archival subtitles",
		Language: "en",
		Default:  true,
		URI:      SubtitleFile,
	}

	for _, rep := range spec.Representations {
		pl, err := buildMediaPlaylist(spec.Segments, rep.ID, false)
		if err != nil {
			return res, fmt.Errorf("representation %s: %w", rep.ID, err)
		}
		params := m3u8.VariantParams{
			Bandwidth:  rep.Bandwidth,
			Codecs:     rep.Codecs,
			Resolution: fmt.Sprintf("%dx%d", rep.Width, rep.Height),
			Name:       rep.Name,
			Subtitles:  "subs",
			Alternatives: []*m3u8.Alternative{
				subAlt,
			},
		}
		master.Append(mediaURI(rep.ID), pl, params)
		path := filepath.Join(spec.OutputDir, mediaURI(rep.ID))
		if err := writeFile(path, pl.Encode().Bytes()); err != nil {
			return res, err
		}
		res.Files = append(res.Files, mediaURI(rep.ID))
	}
	res.SegmentCount = len(spec.Segments) * len(spec.Representations)

	masterPath := filepath.Join(spec.OutputDir, MasterFile)
	if err := writeFile(masterPath, master.Encode().Bytes()); err != nil {
		return res, err
	}
	res.Files = append(res.Files, MasterFile)

	subs, err := buildMediaPlaylist(spec.Segments, "subs", true)
	if err != nil {
		return res, err
	}
	subs.MediaType = m3u8.VOD
	if err := writeFile(filepath.Join(spec.OutputDir, SubtitleFile), subs.Encode().Bytes()); err != nil {
		return res, err
	}
	res.Files = append(res.Files, SubtitleFile)
	res.SubtitleSegs = len(spec.Segments)

	if err := writeSubtitleSegments(spec); err != nil {
		return res, err
	}
	res.Files = append(res.Files, "subs")
	if err := writeMediaStubs(spec); err != nil {
		return res, err
	}
	res.Files = append(res.Files, "media")
	if err := writeAudit(spec, &res); err != nil {
		return res, err
	}
	res.Files = append(res.Files, AuditFile)

	digest, err := DirectoryDigest(spec.OutputDir)
	if err != nil {
		return res, err
	}
	res.SHA256 = digest
	return res, nil
}

func buildMediaPlaylist(segs []Segment, id string, subtitle bool) (*m3u8.MediaPlaylist, error) {
	pl, err := m3u8.NewMediaPlaylist(0, uint(len(segs)))
	if err != nil {
		return nil, err
	}
	pl.SetVersion(6)
	pl.MediaType = m3u8.VOD
	target := uint(0)
	for _, seg := range segs {
		dur := float64(seg.Duration()) / float64(clock.Timescale)
		uri := segmentURI(id, seg.Index)
		if subtitle {
			uri = subtitleSegmentURI(seg.Index)
		}
		if err := pl.Append(uri, dur, ""); err != nil {
			return nil, err
		}
		if d := uint((int64(seg.Duration()) + clock.Timescale - 1) / clock.Timescale); d > target {
			target = d
		}
	}
	if target < 1 {
		target = 1
	}
	pl.SetTargetDuration(target)
	pl.Close()
	return pl, nil
}

// writeMediaStubs creates the per-representation fragment directories the
// playlists reference. The archivist never decodes or rewrites media, so each
// fragment is a placeholder manifest that records its intended byte extent;
// clients restoring the archive replace them with the real bytes.
func writeMediaStubs(spec ManifestSpec) error {
	for _, rep := range spec.Representations {
		dir := filepath.Join(spec.OutputDir, rep.ID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		for _, seg := range spec.Segments {
			name := fmt.Sprintf("seg-%03d.ts", seg.Index)
			stub := fmt.Sprintf("# archivist media placeholder\nrepresentation=%s\nstart_ticks=%d\nend_ticks=%d\n",
				rep.ID, seg.Start, seg.End)
			if err := writeFile(filepath.Join(dir, name), []byte(stub)); err != nil {
				return err
			}
		}
	}
	return nil
}

// writeSubtitleSegments emits one WebVTT file per canonical window carrying the
// cues whose start falls in that half-open window.
func writeSubtitleSegments(spec ManifestSpec) error {
	dir := filepath.Join(spec.OutputDir, "subs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, seg := range spec.Segments {
		name := fmt.Sprintf("seg-%03d.vtt", seg.Index)
		body := buildSubtitleSegment(seg, spec.Subtitles)
		if err := writeFile(filepath.Join(dir, name), body); err != nil {
			return err
		}
	}
	return nil
}

func buildSubtitleSegment(seg Segment, events []model.Event) []byte {
	buf := make([]byte, 0, 256)
	buf = append(buf, "WEBVTT\n\n"...)
	for _, ev := range events {
		if ev.Type != model.TypeSubtitle {
			continue
		}
		if ev.Range.Start < seg.Start || ev.Range.Start >= seg.End {
			continue
		}
		buf = append(buf, fmt.Sprintf("%s --> %s\n%s\n\n",
			formatVTT(int64(ev.Range.Start)), formatVTT(int64(ev.Range.End)), ev.Text)...)
	}
	return buf
}

// formatVTT renders ticks as HH:MM:SS.mmm.
func formatVTT(ticks int64) string {
	totalMS := ticks / (clock.Timescale / 1000)
	ms := totalMS % 1000
	totalS := totalMS / 1000
	s := totalS % 60
	m := (totalS / 60) % 60
	h := totalS / 3600
	return fmt.Sprintf("%02d:%02d:%02d.%03d", h, m, s, ms)
}

// ReadBoundaries decodes a media playlist and returns the cumulative end
// boundaries in ticks, derived from the EXTINF durations as written. It lets
// verification measure deviation from the artifacts rather than from the
// in-memory plan.
func ReadBoundaries(data []byte, capacityHint int) ([]clock.Ticks, error) {
	if capacityHint <= 0 {
		capacityHint = 1
	}
	pl, err := m3u8.NewMediaPlaylist(0, uint(capacityHint))
	if err != nil {
		return nil, err
	}
	if err := pl.DecodeFrom(bytes.NewReader(data), true); err != nil {
		return nil, err
	}
	out := make([]clock.Ticks, 0, pl.Count())
	var acc clock.Ticks
	for _, seg := range pl.Segments {
		if seg == nil {
			continue
		}
		// Recover the exact rational from the decimal EXTINF value. The
		// duration is stored as seconds; convert via nanoseconds to avoid
		// binary floating point drift.
		nanos := int64(seg.Duration*1e9 + 0.5)
		d, err := clock.FromRational(nanos, 1_000_000_000)
		if err != nil {
			return nil, fmt.Errorf("segment %d duration: %w", seg.SeqId, err)
		}
		acc, err = clock.AddChecked(acc, d)
		if err != nil {
			return nil, err
		}
		out = append(out, acc)
	}
	return out, nil
}

// auditSegment is one row of the auditable fragment list.
type auditSegment struct {
	Representation string   `json:"representation"`
	Index          int      `json:"index"`
	StartTicks     int64    `json:"start_ticks"`
	EndTicks       int64    `json:"end_ticks"`
	DurationTicks  int64    `json:"duration_ticks"`
	URI            string   `json:"uri"`
	SubtitleEvents []string `json:"subtitle_event_keys,omitempty"`
	MetadataEvents []string `json:"metadata_event_keys,omitempty"`
	SHA256         string   `json:"sha256"`
}

type auditDocument struct {
	Version          int            `json:"version"`
	SourceDigest     string         `json:"source_digest"`
	Timescale        int64          `json:"timescale"`
	SegmentCount     int            `json:"segment_count"`
	SubtitleSegments int            `json:"subtitle_segments"`
	Representations  int            `json:"representations"`
	Segments         []auditSegment `json:"segments"`
}

func writeAudit(spec ManifestSpec, res *ManifestResult) error {
	subBySeg := map[int][]string{}
	for _, a := range spec.SubtitleEvents {
		subBySeg[a.Segment] = append(subBySeg[a.Segment], a.Event.Key)
	}
	metaBySeg := map[int][]string{}
	for _, a := range spec.Metadata {
		metaBySeg[a.Segment] = append(metaBySeg[a.Segment], a.Event.Key)
	}
	doc := auditDocument{
		Version:          1,
		SourceDigest:     spec.SourceDigest,
		Timescale:        clock.Timescale,
		SegmentCount:     res.SegmentCount,
		SubtitleSegments: res.SubtitleSegs,
		Representations:  len(spec.Representations),
	}
	for _, rep := range spec.Representations {
		for _, seg := range spec.Segments {
			row := auditSegment{
				Representation: rep.ID,
				Index:          seg.Index,
				StartTicks:     int64(seg.Start),
				EndTicks:       int64(seg.End),
				DurationTicks:  int64(seg.Duration()),
				URI:            segmentURI(rep.ID, seg.Index),
				SubtitleEvents: normalizeKeys(subBySeg[seg.Index]),
				MetadataEvents: normalizeKeys(metaBySeg[seg.Index]),
			}
			sum := sha256.Sum256([]byte(row.Representation + "|" + strconv.Itoa(row.Index) + "|" +
				strconv.FormatInt(row.StartTicks, 10) + "|" + strconv.FormatInt(row.EndTicks, 10) + "|" +
				row.URI + "|" + joinKeys(row.SubtitleEvents) + "|" + joinKeys(row.MetadataEvents)))
			row.SHA256 = hex.EncodeToString(sum[:])
			doc.Segments = append(doc.Segments, row)
		}
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFile(filepath.Join(spec.OutputDir, AuditFile), data)
}

func normalizeKeys(keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	out := append([]string(nil), keys...)
	// Sort by the temporal suffix so the audit reads in timeline order, then
	// by key for a total deterministic order.
	sort.Slice(out, func(i, j int) bool {
		si, ei := keyRange(out[i])
		sj, ej := keyRange(out[j])
		if si != sj {
			return si < sj
		}
		if ei != ej {
			return ei < ej
		}
		return out[i] < out[j]
	})
	return out
}

// keyRange extracts the "start-end" suffix of an index key.
func keyRange(key string) (int64, int64) {
	bar := strings.LastIndexByte(key, '|')
	if bar < 0 {
		return 0, 0
	}
	rest := key[bar+1:]
	dash := strings.IndexByte(rest, '-')
	if dash < 0 {
		return 0, 0
	}
	start, err1 := strconv.ParseInt(rest[:dash], 10, 64)
	end, err2 := strconv.ParseInt(rest[dash+1:], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, 0
	}
	return start, end
}

func joinKeys(keys []string) string {
	out := ""
	for i, k := range keys {
		if i > 0 {
			out += "\x1f"
		}
		out += k
	}
	return out
}

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// DirectoryDigest hashes every regular file under dir as
// "<relative path>\0<sha256>\n", in sorted path order. The result is stable
// across clean runs and resumed runs that produce identical artifacts.
func DirectoryDigest(dir string) (string, error) {
	var rels []string
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rels = append(rels, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(rels)
	h := sha256.New()
	for _, rel := range rels {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256(data)
		fmt.Fprintf(h, "%s\x00%s\n", rel, hex.EncodeToString(sum[:]))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}
