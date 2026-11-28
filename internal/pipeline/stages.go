package pipeline

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"mediasync/internal/cache"
	"mediasync/internal/checkpoint"
	"mediasync/internal/manifest"
	"mediasync/internal/model"
	"mediasync/internal/parse"
	"mediasync/internal/provenance"
	"mediasync/internal/timebase"
)

// trackByExt maps source file names to event kinds using a stable suffix.
var trackByExt = map[string]string{
	"subtitle.bin": model.KindSubtitle,
	"chapter.bin":  model.KindChapter,
	"id3.bin":      model.KindID3,
	"emsg.bin":     model.KindEMSG,
	"sei.bin":      model.KindSEI,
}

// Run executes the pipeline and returns terminal metrics.
func (r *Runner) Run() (*Metrics, error) {
	start := time.Now()
	m := &Metrics{}

	cp, err := r.loadOrInitCheckpoint()
	if err != nil {
		return nil, err
	}
	if r.opts.Resume {
		r.record.Decision(provenance.DecisionResumed)
	} else {
		r.record.Decision(provenance.DecisionFresh)
	}

	files, err := r.discover()
	if err != nil {
		return nil, err
	}

	// Stage 1: parse with strict cache revalidation.
	parsed, err := r.stageParse(cp, files, m)
	if err != nil {
		return nil, r.failStage(cp, model.StageParse, err)
	}
	if r.shouldInterrupt(cp, model.StageParse) {
		return m, r.interrupt(cp, model.StageParse)
	}

	// Stage 2: align renditions.
	plan, err := r.stageAlign(cp, parsed, m)
	if err != nil {
		return nil, r.failStage(cp, model.StageAlign, err)
	}
	if r.shouldInterrupt(cp, model.StageAlign) {
		return m, r.interrupt(cp, model.StageAlign)
	}

	// Stage 3: render and atomically publish manifests.
	bundle, err := r.stageManifest(cp, plan, m)
	if err != nil {
		return nil, r.failStage(cp, model.StageManifest, err)
	}

	if err := r.publish(bundle); err != nil {
		return nil, err
	}
	m.ManifestSHA256 = manifest.BundleDigest(bundle)
	m.Outputs = bundle.FileNames()
	r.record.Outputs = map[string]string{}
	for _, name := range bundle.FileNames() {
		r.record.SetOutput(name, manifest.SHA256(bundle.Media[name]))
	}
	cp.MarkStage(model.StageManifest, checkpoint.StatusVerified, m.ManifestSHA256,
		time.Now().UnixMilli())
	r.record.AddStage(provenance.StageRecord{
		Name: model.StageManifest, Status: checkpoint.StatusVerified,
		OutputHash: m.ManifestSHA256,
	})
	if err := r.cp.Save(cp); err != nil {
		return nil, err
	}
	r.record.Finalize()
	if err := r.record.Write(filepath.Join(r.opts.OutputDir, "provenance.json")); err != nil {
		return nil, err
	}
	m.ResumeMS = time.Since(start).Milliseconds()
	return m, nil
}

func (r *Runner) loadOrInitCheckpoint() (*checkpoint.Checkpoint, error) {
	cp, err := r.cp.Load()
	if err != nil {
		return nil, err
	}
	if cp == nil {
		cp = &checkpoint.Checkpoint{
			RunID:       r.record.RunID,
			ParamsHash:  r.paramsHash(),
			Stages:      map[string]*checkpoint.Stage{},
			InterruptAt: r.opts.InterruptAfter,
		}
	} else if !r.opts.Resume {
		// A non-resume run starts from a clean, trusted-empty prefix.
		cp = &checkpoint.Checkpoint{
			RunID:       r.record.RunID,
			ParamsHash:  r.paramsHash(),
			Stages:      map[string]*checkpoint.Stage{},
			InterruptAt: r.opts.InterruptAfter,
		}
	}
	return cp, nil
}

func (r *Runner) paramsHash() string {
	h := sha256Sum([]byte(fmt.Sprintf("%s|%d|%d", r.opts.InputDir, r.opts.SegmentCount,
		len(r.opts.Renditions))))
	return h
}

func (r *Runner) discover() ([]discoveredFile, error) {
	var out []discoveredFile
	err := filepath.WalkDir(r.opts.InputDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		base := filepath.Base(path)
		kind, ok := trackByExt[base]
		if !ok {
			return nil
		}
		rel, err := filepath.Rel(r.opts.InputDir, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return model.NewError(model.ErrCodeHashMismatch, rel, kind, "unreadable: "+err.Error())
		}
		if int64(len(data)) > model.MaxMetadataBytes {
			return model.ByteError(model.ErrCodeOversize, rel, kind, -1, 0,
				"source file exceeds 64 MiB")
		}
		out = append(out, discoveredFile{
			kind: kind, relPath: rel, absPath: path, data: data,
			originID: r.originID(rel),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, model.NewError(model.ErrCodeArgument, r.opts.InputDir, "",
			"no recognized source tracks found")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].relPath < out[j].relPath })
	return out, nil
}

func (r *Runner) originID(rel string) string {
	return filepath.ToSlash(filepath.Join("origin", rel))
}

func (r *Runner) stageParse(cp *checkpoint.Checkpoint, files []discoveredFile,
	m *Metrics) (map[string][]model.Event, error) {
	result := map[string][]model.Event{}
	totalEvents := 0
	logicalEvents := 0
	r.record.AddStage(provenance.StageRecord{Name: model.StageParse, Status: checkpoint.StatusRunning,
		StartedAt: time.Now().UnixMilli()})

	for _, f := range files {
		sourceHash := cache.HashBytes(f.data)
		fp := cache.Fingerprint{
			SourceHash:    sourceHash,
			OriginID:      f.originID,
			ParserVersion: parse.ParserVersion(f.kind),
			TimebaseCfg:   fmt.Sprintf("grid=%d", timebase.TicksPerSecond),
		}
		// A cache hit is never trusted blindly: Lookup revalidates the
		// fingerprint and payload hash against the freshly read source, so
		// a valid entry is reused on any run, not only during resume.
		entry, lerr := r.cache.Lookup(fp)
		if lerr != nil {
			r.record.Decision(provenance.DecisionInvalidated)
			entry = nil
		}
		var events []model.Event
		if entry != nil {
			events = entry.Events
			m.CacheHits++
			r.record.Decision(provenance.DecisionCacheHit)
		} else {
			evs, perr := parse.Parse(f.kind, f.relPath, f.data)
			if perr != nil {
				return nil, perr
			}
			events = evs
			if _, perr := r.cache.Put(fp, events); perr != nil {
				return nil, perr
			}
			m.CacheMisses++
			r.record.Decision(provenance.DecisionCacheMiss)
		}
		m.SourceHashVerified++
		var ranges []model.ByteRange
		for _, ev := range events {
			ranges = append(ranges, ev.Origin)
		}
		r.record.AddInput(provenance.InputRef{
			Material: f.relPath, Track: f.kind, SourceHash: sourceHash,
			OriginID: f.originID, ParserVersion: fp.ParserVersion,
			TimebaseCfg: fp.TimebaseCfg, Bytes: int64(len(f.data)), Ranges: ranges,
		})
		result[f.relPath] = events
		totalEvents += len(events)
		// Logical events count only the reference rendition r0; other
		// renditions are representations of the same program timeline.
		if filepath.Dir(f.relPath) == "r0" {
			logicalEvents += len(events)
		}
	}
	if logicalEvents == 0 {
		logicalEvents = totalEvents
	}
	m.Events = logicalEvents
	hash := cache.HashEvents(flatten(result))
	cp.MarkStage(model.StageParse, checkpoint.StatusVerified, hash, time.Now().UnixMilli())
	r.record.AddStage(provenance.StageRecord{Name: model.StageParse,
		Status: checkpoint.StatusVerified, OutputHash: hash, EndedAt: time.Now().UnixMilli()})
	if err := r.cp.Save(cp); err != nil {
		return nil, err
	}
	return result, nil
}

func flatten(in map[string][]model.Event) []model.Event {
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []model.Event
	for _, k := range keys {
		out = append(out, in[k]...)
	}
	return out
}
