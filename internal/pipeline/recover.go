// Package pipeline orchestrates fixture ingest: parse, checkpoint into the
// index, align onto canonical boundaries, emit HLS manifests and verify the
// result. It is the only package that knows the order of the subsystems.
package pipeline

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"archivist/internal/align"
	"archivist/internal/clock"
	"archivist/internal/diag"
	"archivist/internal/index"
	"archivist/internal/ingest"
	"archivist/internal/model"
)

// Exit codes shared by the CLI.
const (
	ExitOK          = 0
	ExitFatal       = 2
	ExitInterrupted = 75
)

// ErrInterrupted is returned when the run stops after the requested number of
// committed chunks.
var ErrInterrupted = errors.New("pipeline: interrupted by request")

// Options controls one ingest or resume run.
type Options struct {
	Input          string
	Work           string
	Out            string // manifest directory; defaults to Work/out
	ChunkEvents    int
	Strict         bool
	InterruptAfter int // >0 simulates a crash after N committed chunks
}

// Report is the terminal summary of a run.
type Report struct {
	BadInputs           int
	FirstBadOffset      int64
	HasFirstOffset      bool
	OffsetErrorBytes    int64 // events admitted from damaged sources after the first bad offset
	Representations     int
	AlignmentErrorTicks int64
	Resumed             bool
	RolledBack          int
	Rebuilt             bool
	DuplicateEvents     int
	TotalEvents         int
	CommittedChunks     int
	Segments            int
	SubtitleSegments    int
	OutputSHA256        string
	ResumeMillis        int64
	Findings            []*diag.Error
	ManifestDir         string
}

// Run executes the full pipeline. On ErrInterrupted the checkpoint is intact
// and Report.ResumeMillis is zero.
func Run(opts Options) (Report, error) {
	var rep Report
	started := time.Now()
	if opts.Input == "" || opts.Work == "" {
		return rep, diag.New("params", diag.KindParam, "", diag.UnknownOffset, clock.Range{}, false, false,
			fmt.Errorf("input and work are required"))
	}
	if opts.ChunkEvents <= 0 {
		return rep, diag.New("params", diag.KindParam, "", diag.UnknownOffset, clock.Range{}, false, false,
			fmt.Errorf("chunk-events must be positive"))
	}
	outDir := opts.Out
	if outDir == "" {
		outDir = filepath.Join(opts.Work, "out")
	}

	scan, err := ingest.Scan(opts.Input, ingest.ScanOptions{})
	if err != nil {
		if d, ok := diag.As(err); ok {
			return rep, d
		}
		return rep, err
	}
	rep.BadInputs = scan.BadInputs
	rep.FirstBadOffset = scan.FirstBadOffset
	rep.HasFirstOffset = scan.HasFirstOffset
	rep.Representations = len(scan.Representations)
	rep.Findings = scan.Findings
	if opts.Strict && scan.BadInputs > 0 {
		// Strict mode fails fast on the first located bad record and keeps its
		// full diagnostic; normal mode isolates it and continues.
		return rep, scan.Findings[0]
	}
	if scan.Segments <= 0 || scan.SegmentTicks <= 0 {
		return rep, diag.New("manifest", diag.KindInvalid, "", diag.UnknownOffset, clock.Range{}, false, false,
			fmt.Errorf("manifest lacks segment geometry"))
	}

	store, err := index.Open(opts.Work, scan.SourceDigest, opts.ChunkEvents)
	if err != nil {
		return rep, moduleErr("index.open", err)
	}
	defer store.Close()
	info := store.OpenInfo()
	rep.Resumed = info.State.CommittedChunks > 0
	rep.RolledBack = info.RolledBack
	rep.Rebuilt = info.Rebuilt

	// Admit events in canonical archival order, one chunk per batch. A
	// previously committed prefix is re-offered and rejected as duplicates, so
	// a resumed run continues exactly where the checkpoint left off.
	chunks := chunkEvents(scan.Events, opts.ChunkEvents)
	interrupted := false
	for i, batch := range chunks {
		if opts.InterruptAfter > 0 && i >= opts.InterruptAfter {
			interrupted = true
			break
		}
		dups, err := store.Add(batch)
		rep.DuplicateEvents += dups
		if err != nil {
			return rep, moduleErr("index.add", err)
		}
	}
	if interrupted {
		rep.CommittedChunks = store.State().CommittedChunks
		rep.TotalEvents = store.Len()
		rep.ResumeMillis = time.Since(started).Milliseconds()
		return rep, ErrInterrupted
	}
	if err := store.MarkComplete(); err != nil {
		return rep, moduleErr("index.complete", err)
	}

	admitted := store.Events()
	rep.TotalEvents = len(admitted)
	rep.CommittedChunks = store.State().CommittedChunks
	rep.OffsetErrorBytes = offsetErrorBytes(scan, admitted)

	segs, err := align.BuildSegments(scan.Segments, clock.Ticks(scan.SegmentTicks))
	if err != nil {
		return rep, moduleErr("align.build", err)
	}
	assignments, findings := align.Assign(admitted, segs)
	rep.Findings = append(rep.Findings, findings...)
	var meta, subs []align.Assignment
	for _, a := range assignments {
		if a.Event.Type == model.TypeSubtitle {
			subs = append(subs, a)
		} else {
			meta = append(meta, a)
		}
	}

	// Subtitle events must be written as their own track; metadata events are
	// attributed to media fragments.
	subEvents := make([]model.Event, 0, len(subs))
	for _, a := range subs {
		subEvents = append(subEvents, a.Event)
	}
	staged, err := stageDir(outDir)
	if err != nil {
		return rep, err
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(staged)
		}
	}()
	res, err := align.WriteManifests(align.ManifestSpec{
		OutputDir:       staged,
		Segments:        segs,
		Representations: scan.Representations,
		Subtitles:       subEvents,
		SubtitleEvents:  subs,
		Metadata:        meta,
		SourceDigest:    scan.SourceDigest,
	})
	if err != nil {
		return rep, err
	}
	// Measure boundary deviation by reading each written media playlist back,
	// not from the in-memory plan, so the report reflects the actual artifacts.
	for _, r := range scan.Representations {
		data, err := os.ReadFile(filepath.Join(staged, r.ID+".m3u8"))
		if err != nil {
			return rep, err
		}
		boundaries, err := align.ReadBoundaries(data, len(segs))
		if err != nil {
			return rep, fmt.Errorf("read %s boundaries: %w", r.ID, err)
		}
		d, err := align.BoundaryDeviation(segs, boundaries)
		if err != nil {
			return rep, fmt.Errorf("alignment %s: %w", r.ID, err)
		}
		if int64(d) > rep.AlignmentErrorTicks {
			rep.AlignmentErrorTicks = int64(d)
		}
	}
	if err := publishDir(staged, outDir); err != nil {
		return rep, err
	}
	published = true
	rep.Segments = len(segs) * len(scan.Representations)
	rep.SubtitleSegments = res.SubtitleSegs
	rep.OutputSHA256 = res.SHA256
	rep.ManifestDir = outDir
	rep.ResumeMillis = time.Since(started).Milliseconds()
	return rep, nil
}

// stageDir creates a fresh sibling staging directory next to outDir so a
// manifest set is only visible once fully written.
func stageDir(outDir string) (string, error) {
	parent := filepath.Dir(outDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", err
	}
	staged, err := os.MkdirTemp(parent, filepath.Base(outDir)+".staging-")
	if err != nil {
		return "", err
	}
	return staged, nil
}

// publishDir atomically replaces outDir with staged. The previous set is moved
// aside first so the visible directory is never a mixture of both runs.
func publishDir(staged, outDir string) error {
	old := outDir + ".previous"
	_ = os.RemoveAll(old)
	if _, err := os.Stat(outDir); err == nil {
		if err := os.Rename(outDir, old); err != nil {
			return fmt.Errorf("stage old manifests: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(staged, outDir); err != nil {
		// Restore the previous set so a failed publish is a no-op.
		_ = os.Rename(old, outDir)
		return fmt.Errorf("publish manifests: %w", err)
	}
	return os.RemoveAll(old)
}

// moduleErr wraps an operational error from a subsystem so every surfaced
// failure carries the shared diagnostic fields (track, offset, range,
// recoverability). Errors already in diagnostic form are preserved.
func moduleErr(op string, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := diag.As(err); ok {
		return err
	}
	return diag.Wrap(err, op, diag.KindIO, "", diag.UnknownOffset)
}

// chunkEvents splits events into consecutive fixed-size batches.
func chunkEvents(events []model.Event, size int) [][]model.Event {
	if size <= 0 || len(events) == 0 {
		return nil
	}
	var out [][]model.Event
	for start := 0; start < len(events); start += size {
		end := start + size
		if end > len(events) {
			end = len(events)
		}
		out = append(out, events[start:end])
	}
	return out
}

// offsetErrorBytes counts bytes of admitted events that start at or beyond the
// first bad offset within their own source file, i.e. artifacts recovered from
// a damaged region. Offsets are compared only within a file: the same offset in
// a different source is unrelated. The acceptance report requires this to be
// zero, so damaged regions must be isolated rather than admitted.
func offsetErrorBytes(scan ingest.ScanResult, admitted []model.Event) int64 {
	firstByFile := make(map[string]int64)
	for _, f := range scan.Findings {
		if f.Offset == diag.UnknownOffset || f.File == "" {
			continue
		}
		if cur, ok := firstByFile[f.File]; !ok || f.Offset < cur {
			firstByFile[f.File] = f.Offset
		}
	}
	var total int64
	for _, ev := range admitted {
		first, ok := firstByFile[ev.File]
		if !ok {
			continue
		}
		if ev.Offset >= first {
			total += int64(len(ev.Text))
		}
	}
	return total
}

// Verify compares a resumed work directory's manifests against a clean run's.
type VerifyResult struct {
	Equal         bool
	ResumedSHA256 string
	CleanSHA256   string
	ResumedEvents int
	CleanEvents   int
	Differences   []string
}

// VerifyAgainst compares the manifests under resumedDir with those under
// cleanDir. Both must contain the same file set with identical contents. The
// reported event counts are recovered from the audit fragment lists so the
// comparison covers timeline content, not just file hashes.
func VerifyAgainst(resumedDir, cleanDir string) (VerifyResult, error) {
	var vr VerifyResult
	rd, err := align.DirectoryDigest(resumedDir)
	if err != nil {
		return vr, err
	}
	cd, err := align.DirectoryDigest(cleanDir)
	if err != nil {
		return vr, err
	}
	vr.ResumedSHA256, vr.CleanSHA256 = rd, cd
	vr.ResumedEvents = auditEventCount(resumedDir)
	vr.CleanEvents = auditEventCount(cleanDir)
	vr.Equal = rd == cd && vr.ResumedEvents == vr.CleanEvents
	if !vr.Equal {
		vr.Differences = diffDirectories(resumedDir, cleanDir)
		if vr.ResumedEvents != vr.CleanEvents {
			vr.Differences = append(vr.Differences,
				fmt.Sprintf("event counts differ: resumed %d clean %d", vr.ResumedEvents, vr.CleanEvents))
		}
	}
	return vr, nil
}

// auditEventCount reads segments.json and sums the distinct event keys per
// fragment for one representation (metadata is replicated per rendition).
func auditEventCount(dir string) int {
	data, err := os.ReadFile(filepath.Join(dir, align.AuditFile))
	if err != nil {
		return 0
	}
	var doc struct {
		Segments []struct {
			Representation string   `json:"representation"`
			SubtitleEvents []string `json:"subtitle_event_keys"`
			MetadataEvents []string `json:"metadata_event_keys"`
		} `json:"segments"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return 0
	}
	seen := make(map[string]struct{})
	for _, seg := range doc.Segments {
		for _, k := range seg.SubtitleEvents {
			seen[k] = struct{}{}
		}
		for _, k := range seg.MetadataEvents {
			seen[k] = struct{}{}
		}
	}
	return len(seen)
}

func diffDirectories(a, b string) []string {
	relA := listFiles(a)
	relB := listFiles(b)
	setA := make(map[string]struct{}, len(relA))
	for _, r := range relA {
		setA[r] = struct{}{}
	}
	setB := make(map[string]struct{}, len(relB))
	for _, r := range relB {
		setB[r] = struct{}{}
	}
	var out []string
	for _, r := range relA {
		if _, ok := setB[r]; !ok {
			out = append(out, "only in resumed: "+r)
		}
	}
	for _, r := range relB {
		if _, ok := setA[r]; !ok {
			out = append(out, "only in clean: "+r)
		}
	}
	sort.Strings(out)
	return out
}

func listFiles(dir string) []string {
	var out []string
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if rel, err := filepath.Rel(dir, path); err == nil {
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(out)
	return out
}
