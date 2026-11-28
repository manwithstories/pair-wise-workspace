// Package pipeline orchestrates fixture ingest: parse, checkpoint into the
// index, align onto canonical boundaries, emit HLS manifests and verify the
// result. It is the only package that knows the order of the subsystems.
package pipeline

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
