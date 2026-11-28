package ingest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"archivist/internal/clock"
	"archivist/internal/diag"
	"archivist/internal/model"
)

// Representation describes one bitrate rendition in the input tree.
type Representation struct {
	ID        string // short stable id, e.g. "r0"
	Name      string // directory name, e.g. "720p"
	Bandwidth uint32
	Width     int
	Height    int
	Codecs    string
	Subtitle  string // subtitle source file, relative to root
}

// SourceFile is one discovered input file.
type SourceFile struct {
	Rel    string // path relative to the input root, slash-separated
	Abs    string
	Size   int64
	Digest string // sha256 of the file contents
}

// ScanOptions controls source discovery and parsing limits.
type ScanOptions struct {
	MaxFileBytes int64 // 0 means default 64 MiB
	// AllowDamage is retained for callers that want to ignore even fatal
	// findings; the scanners always stop on unrecoverable input. Recoverable
	// findings are always isolated and reported.
	AllowDamage bool
}

// ScanResult is the full product of ingesting an input tree.
type ScanResult struct {
	Root            string
	SourceDigest    string
	Segments        int
	SegmentTicks    int64
	Timescale       int64
	Files           []SourceFile
	Events          []model.Event
	Representations []Representation
	Findings        []*diag.Error
	BadInputs       int
	FirstBadOffset  int64
	HasFirstOffset  bool
}

const (
	defaultMaxFileBytes = 64 << 20
	maxRepresentations  = 32
	maxManifestFiles    = 1024
	maxSegments         = 1 << 16
)

// FindingsFirstOffset returns the smallest byte offset among findings, which
// is the first bad input position seen by the scan.
func (r ScanResult) FindingsFirstOffset() (int64, bool) {
	if r.HasFirstOffset {
		return r.FirstBadOffset, true
	}
	return diag.UnknownOffset, false
}

// ManifestFile declares one input file's role.
type ManifestFile struct {
	Rel     string
	Track   string
	Type    model.EventType
	Codec   string
	StartMS int64
}

// Manifest is the fixture-authored description of the input tree, read before
// scanning so tracks and representations are known without guessing.
type Manifest struct {
	Representations []Representation
	Files           []ManifestFile
	Timescale       int64
	Segments        int   // canonical segments per representation
	SegmentTicks    int64 // canonical segment duration in ticks
}

// LoadManifest reads manifest.json from root.
func LoadManifest(root string) (Manifest, error) {
	var m Manifest
	path := filepath.Join(root, "manifest.json")
	f, err := os.Open(path)
	if err != nil {
		return m, fmt.Errorf("open manifest: %w", err)
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 1<<20))
	if err := dec.Decode(&m); err != nil {
		return m, fmt.Errorf("parse manifest: %w", err)
	}
	if m.Timescale <= 0 {
		m.Timescale = clock.Timescale
	}
	if len(m.Representations) == 0 {
		return m, errors.New("manifest lists no representations")
	}
	if len(m.Representations) > maxRepresentations {
		return m, fmt.Errorf("manifest lists %d representations, limit %d", len(m.Representations), maxRepresentations)
	}
	if len(m.Files) > maxManifestFiles {
		return m, fmt.Errorf("manifest lists %d files, limit %d", len(m.Files), maxManifestFiles)
	}
	if m.Segments < 0 || m.Segments > maxSegments {
		return m, fmt.Errorf("manifest segment count %d out of range", m.Segments)
	}
	seen := make(map[string]struct{}, len(m.Representations))
	for _, r := range m.Representations {
		if r.ID == "" || strings.ContainsAny(r.ID, "/\\") || r.ID == "." || r.ID == ".." {
			return m, fmt.Errorf("invalid representation id %q", r.ID)
		}
		if _, dup := seen[r.ID]; dup {
			return m, fmt.Errorf("duplicate representation id %q", r.ID)
		}
		seen[r.ID] = struct{}{}
	}
	return m, nil
}

// Scan reads the input tree, digests every source, parses each declared file
// and returns normalized events. A file larger than MaxFileBytes is a fatal
// input error. The digest binds file names, sizes and contents so any change to
// the source set changes every index key.
func Scan(root string, opts ScanOptions) (ScanResult, error) {
	res := ScanResult{Root: root, FirstBadOffset: diag.UnknownOffset}
	maxBytes := opts.MaxFileBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxFileBytes
	}
	m, err := LoadManifest(root)
	if err != nil {
		return res, err
	}
	res.Representations = m.Representations
	res.Segments = m.Segments
	res.SegmentTicks = m.SegmentTicks
	res.Timescale = m.Timescale
	sum := sha256.New()
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Rel < m.Files[j].Rel })
	type loaded struct {
		file ManifestFile
		data []byte
	}
	var sources []loaded
	for _, mf := range m.Files {
		if mf.Rel == "" || filepath.IsAbs(mf.Rel) || strings.Contains(mf.Rel, "..") {
			return res, fmt.Errorf("invalid source path %q", mf.Rel)
		}
		abs := filepath.Join(root, filepath.FromSlash(mf.Rel))
		info, err := os.Stat(abs)
		if err != nil {
			return res, fmt.Errorf("stat %s: %w", mf.Rel, err)
		}
		if info.Size() > maxBytes {
			return res, fmt.Errorf("%s: size %d exceeds limit %d", mf.Rel, info.Size(), maxBytes)
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			return res, fmt.Errorf("read %s: %w", mf.Rel, err)
		}
		digest := sha256Hex(data)
		res.Files = append(res.Files, SourceFile{Rel: mf.Rel, Abs: abs, Size: info.Size(), Digest: digest})
		// Source digest uses fixed field widths so concatenation is unambiguous.
		fmt.Fprintf(sum, "%08x%s\x00%016x\x00%s", len(mf.Rel), mf.Rel, len(data), digest)
		sources = append(sources, loaded{file: mf, data: data})
	}
	res.SourceDigest = "sha256:" + hex.EncodeToString(sum.Sum(nil))
	for _, src := range sources {
		events, findings := parseSource(src.data, src.file, res.SourceDigest)
		for i := range events {
			events[i].File = src.file.Rel
		}
		res.Events = append(res.Events, events...)
		for _, f := range findings {
			if f.File == "" {
				f.File = src.file.Rel
			}
			res.Findings = append(res.Findings, f)
			res.BadInputs++
			if f.Offset != diag.UnknownOffset && (!res.HasFirstOffset || f.Offset < res.FirstBadOffset) {
				res.FirstBadOffset = f.Offset
				res.HasFirstOffset = true
			}
			if !f.Recoverable {
				// Unrecoverable input always stops the scan, in either mode.
				return res, f
			}
		}
	}
	res.Events, _ = model.SortAndDedupe(res.Events)
	return res, nil
}

func parseSource(data []byte, mf ManifestFile, digest string) ([]model.Event, []*diag.Error) {
	startTick := clock.Ticks(0)
	if mf.StartMS > 0 {
		t, err := clock.FromMillis(mf.StartMS)
		if err != nil {
			return nil, []*diag.Error{diag.New("scan.start", diag.KindOverflow, mf.Track, diag.UnknownOffset, clock.Range{}, false, false, err)}
		}
		startTick = t
	}
	switch mf.Type {
	case model.TypeSubtitle:
		var r SubtitleParseResult
		if strings.HasSuffix(mf.Rel, ".srt") {
			r = ParseSRT(data, mf.Track, mf.Rel, digest)
		} else {
			r = ParseWebVTT(data, mf.Track, mf.Rel, digest)
		}
		return r.Events, r.Findings
	case model.TypeID3:
		r := ParseID3(data, mf.Track, mf.Rel, digest, startTick)
		return r.Events, r.Findings
	case model.TypeEmsg:
		r := ParseEmsg(data, mf.Track, mf.Rel, digest, clock.Timescale)
		return r.Events, r.Findings
	case model.TypeSEI:
		r := ParseSEI(data, mf.Track, mf.Rel, digest, mf.Codec)
		return r.Events, r.Findings
	default:
		err := diag.New("scan.type", diag.KindParam, mf.Track, diag.UnknownOffset, clock.Range{}, false, false,
			fmt.Errorf("unknown event type %q", mf.Type))
		return nil, []*diag.Error{err}
	}
}

func sha256Hex(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// WriteManifest serializes a manifest for fixture generation.
func WriteManifest(root string, m Manifest) error {
	if len(m.Representations) == 0 {
		return errors.New("manifest needs at least one representation")
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, "manifest.json"), append(data, '\n'), 0o644)
}
