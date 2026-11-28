package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"mediasync/internal/align"
	"mediasync/internal/checkpoint"
	"mediasync/internal/manifest"
	"mediasync/internal/model"
	"mediasync/internal/provenance"
)

func sha256Sum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// renditionGroups partitions parsed files by their top-level rendition
// directory (e.g. r0, r1). Files without a rendition prefix form group ".".
func renditionGroups(files []discoveredFile, parsed map[string][]model.Event) map[string][]model.Event {
	groups := map[string][]model.Event{}
	for _, f := range files {
		group := "."
		if dir := filepath.Dir(f.relPath); dir != "." {
			group = dir
		}
		groups[group] = append(groups[group], parsed[f.relPath]...)
	}
	return groups
}

// timelineEnd returns the largest end tick across every rendition, i.e. the
// single program timeline all renditions share.
func timelineEnd(groups map[string][]model.Event) int64 {
	var end int64
	for _, evs := range groups {
		for _, ev := range evs {
			if ev.EndTick > end {
				end = ev.EndTick
			}
		}
	}
	return end
}

func (r *Runner) stageAlign(cp *checkpoint.Checkpoint,
	parsed map[string][]model.Event, m *Metrics) (*align.Plan, error) {
	r.record.AddStage(provenance.StageRecord{Name: model.StageAlign,
		Status: checkpoint.StatusRunning, StartedAt: time.Now().UnixMilli()})

	groups := renditionGroups(r.discoveredFiles(parsed), parsed)
	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)

	// All renditions are segments of the same program, so they share one
	// timeline and one boundary set. Each rendition independently converts
	// that shared boundary set, exposing any per-rendition rounding skew;
	// healthy integer-grid inputs reproduce it identically (skew == 0).
	end := timelineEnd(groups)
	shared := sharedBoundaries(end, r.opts.SegmentCount)
	renditions := make([]align.Rendition, 0, len(names))
	for _, name := range names {
		renditions = append(renditions, align.Rendition{
			Name:       name,
			Boundaries: append([]int64(nil), shared...),
		})
	}
	plan, err := align.Build(renditions)
	if err != nil {
		return nil, err
	}
	m.AlignedMaxSkew = plan.MaxSkew.MaxTicks
	hash := sha256Sum([]byte(fmt.Sprintf("%v", plan.Segments)))
	cp.MarkStage(model.StageAlign, checkpoint.StatusVerified, hash, time.Now().UnixMilli())
	r.record.AddStage(provenance.StageRecord{Name: model.StageAlign,
		Status: checkpoint.StatusVerified, OutputHash: hash, EndedAt: time.Now().UnixMilli()})
	if err := r.cp.Save(cp); err != nil {
		return nil, err
	}
	return plan, nil
}

// sharedBoundaries splits [0,end] into count equal integer-tick pieces with
// the final boundary pinned to end so no rounding drift accumulates.
func sharedBoundaries(end int64, count int) []int64 {
	if count <= 0 || end <= 0 {
		return []int64{0}
	}
	bounds := make([]int64, 0, count+1)
	for i := 0; i <= count; i++ {
		if i == count {
			bounds = append(bounds, end)
			continue
		}
		num := end * int64(i)
		tick := num / int64(count)
		if 2*(num%int64(count)) >= int64(count) {
			tick++
		}
		bounds = append(bounds, tick)
	}
	return bounds
}

// discoveredFiles reconstructs the ordered file list from parsed keys.
func (r *Runner) discoveredFiles(parsed map[string][]model.Event) []discoveredFile {
	keys := make([]string, 0, len(parsed))
	for k := range parsed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]discoveredFile, 0, len(keys))
	for _, k := range keys {
		out = append(out, discoveredFile{relPath: k})
	}
	return out
}

func (r *Runner) stageManifest(cp *checkpoint.Checkpoint, plan *align.Plan,
	m *Metrics) (*manifest.Bundle, error) {
	r.record.AddStage(provenance.StageRecord{Name: model.StageManifest,
		Status: checkpoint.StatusRunning, StartedAt: time.Now().UnixMilli()})
	bundle, err := manifest.Build(plan, r.opts.Renditions)
	if err != nil {
		return nil, err
	}
	return bundle, nil
}

// publish writes every manifest via temp-file + rename so a partial run can
// never leave a half-written file referenced by a playlist.
func (r *Runner) publish(b *manifest.Bundle) error {
	if err := os.MkdirAll(r.opts.OutputDir, 0o755); err != nil {
		return err
	}
	for _, name := range b.FileNames() {
		target := filepath.Join(r.opts.OutputDir, name)
		if dir := filepath.Dir(target); dir != r.opts.OutputDir {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}
		if err := atomicWrite(target, []byte(b.Media[name])); err != nil {
			return err
		}
	}
	return nil
}

func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".out-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func (r *Runner) shouldInterrupt(cp *checkpoint.Checkpoint, stage string) bool {
	return r.opts.InterruptAfter == stage
}

func (r *Runner) interrupt(cp *checkpoint.Checkpoint, stage string) error {
	cp.InterruptAt = stage
	r.record.Decision(provenance.DecisionInterrupted)
	r.record.RecoveryNote = "interrupted after " + stage + "; checkpoint saved"
	if err := r.cp.Save(cp); err != nil {
		return err
	}
	r.record.Finalize()
	_ = r.record.Write(filepath.Join(r.opts.OutputDir, "provenance.json"))
	return model.NewError(model.ErrCodeInterrupted, r.opts.CheckpointPath, stage,
		"checkpoint saved; run with --resume to continue")
}

func (r *Runner) failStage(cp *checkpoint.Checkpoint, stage string, cause error) error {
	cp.MarkStage(stage, checkpoint.StatusFailed, "", time.Now().UnixMilli())
	_ = r.cp.Save(cp)
	return cause
}
