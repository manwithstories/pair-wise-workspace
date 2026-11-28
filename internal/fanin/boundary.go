// Package fanin joins the rendition timelines on the shared integer-rational
// clock and verifies first/last frame edges, audio sample boundaries and the
// recovery ranges before any remux commit is allowed.
package fanin

import (
	"sort"

	"archivist/internal/demux"
	"archivist/internal/model"
	"archivist/internal/repair"
)

// Report is the boundary evidence for one package.
type Report struct {
	VideoTrack       string
	AudioTrack       string
	Renditions       []string
	FirstPTS         model.Rat
	LastEndPTS       model.Rat
	FrameCount       int
	AudioBlocks      int
	SampleSpan       int64
	AVSyncMaxMs      float64
	RecoveredWindows int
	OpenWindows      []string // windows still missing blocks after recovery
}

// Check validates every rendition timeline against the shared clock. Any
// inconsistency returns a model.CodeBoundary fault and no commit proceeds.
func Check(videoTrack, audioTrack string,
	frames map[string][]*demux.Record, audio []*demux.Record,
	rep *repair.Report) (*Report, error) {

	rends := make([]string, 0, len(frames))
	for name := range frames {
		rends = append(rends, name)
	}
	sort.Strings(rends)
	if len(rends) == 0 {
		return nil, model.New(model.CodeBoundary, "no video renditions to fan in")
	}
	out := &Report{VideoTrack: videoTrack, AudioTrack: audioTrack, Renditions: rends}

	var refFirst, refLastEnd model.Rat
	var refSeqs []int64
	for _, name := range rends {
		// Group first, then sort: the bundle's global order may interleave
		// renditions, so sorting must happen per rendition timeline.
		rs := sortedFrames(frames[name])
		if len(rs) == 0 {
			return nil, model.WithField(model.New(model.CodeBoundary, "empty rendition timeline"),
				"rendition", name)
		}
		seqs, err := checkContiguous(rs)
		if err != nil {
			return nil, model.WithField(err, "rendition", name)
		}
		lastEnd, err := rs[len(rs)-1].PTS.Add(rs[len(rs)-1].Duration)
		if err != nil {
			return nil, model.Wrap(model.CodeClock, "last frame edge overflow", err)
		}
		first := rs[0].PTS
		if name == rends[0] {
			refFirst, refLastEnd, refSeqs = first, lastEnd, seqs
			out.FirstPTS, out.LastEndPTS, out.FrameCount = first, lastEnd, len(rs)
		} else {
			if first.Cmp(refFirst) != 0 {
				return nil, model.WithFields(model.New(model.CodeBoundary, "first frame PTS diverges across renditions"),
					"rendition", name, "got", first.String(), "want", refFirst.String())
			}
			if lastEnd.Cmp(refLastEnd) != 0 {
				return nil, model.WithFields(model.New(model.CodeBoundary, "last frame edge diverges across renditions"),
					"rendition", name, "got", lastEnd.String(), "want", refLastEnd.String())
			}
			if !equalSeqs(seqs, refSeqs) {
				return nil, model.WithField(model.New(model.CodeBoundary, "frame sequence ranges diverge"),
					"rendition", name)
			}
		}
	}

	if err := checkAudio(audio, frames[rends[0]], out); err != nil {
		return nil, err
	}
	if rep != nil {
		for _, w := range rep.Windows {
			if w.Status == repair.StatusRecovered {
				out.RecoveredWindows++
			}
			if w.Status == repair.StatusUnrecoverable {
				out.OpenWindows = append(out.OpenWindows, w.Key)
			}
		}
	}
	if len(out.OpenWindows) > 0 {
		// Reported, not a boundary fault: unrecovered damage maps to exit 3,
		// while clock/boundary failures map to exit 4. The pipeline decides.
		return out, nil
	}
	return out, nil
}

func sortedFrames(rs []*demux.Record) []*demux.Record {
	out := append([]*demux.Record(nil), rs...)
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

// nearestFrame returns the frame whose PTS is closest to the target.
func nearestFrame(frames []*demux.Record, target model.Rat) *demux.Record {
	if len(frames) == 0 {
		return nil
	}
	best := frames[0]
	bestDiff := absRat(best.PTS, target)
	for _, f := range frames[1:] {
		d := absRat(f.PTS, target)
		if d.Cmp(bestDiff) < 0 {
			best, bestDiff = f, d
		}
	}
	return best
}

func absRat(a, b model.Rat) model.Rat {
	d, err := a.Sub(b)
	if err != nil {
		return a
	}
	if d.Num() < 0 {
		d, _ = model.NewRat(-d.Num(), d.Den())
	}
	return d
}

// checkContiguous enforces seq step 1 and monotonic PTS, returning the seq list.
func checkContiguous(rs []*demux.Record) ([]int64, error) {
	seqs := make([]int64, 0, len(rs))
	for i, r := range rs {
		seqs = append(seqs, r.Seq)
		if i > 0 {
			if r.Seq != rs[i-1].Seq+1 {
				return nil, model.WithFields(model.New(model.CodeBoundary, "frame sequence gap"),
					"prev", rs[i-1].Seq, "seq", r.Seq)
			}
			if r.PTS.Cmp(rs[i-1].PTS) <= 0 {
				return nil, model.New(model.CodeClock, "PTS not strictly advancing")
			}
		}
	}
	return seqs, nil
}

// checkAudio verifies sample-position contiguity and measures A/V clock offset.
func checkAudio(audio []*demux.Record, refFrames []*demux.Record, out *Report) error {
	if len(audio) == 0 {
		return nil // video-only packages are legal
	}
	blocks := append([]*demux.Record(nil), audio...)
	sort.Slice(blocks, func(i, j int) bool { return blocks[i].Seq < blocks[j].Seq })
	var maxMs float64
	var nextSample int64 = -1
	for _, blk := range blocks {
		if nextSample >= 0 && blk.SampleStart != nextSample {
			return model.WithFields(model.New(model.CodeBoundary, "audio sample boundary discontinuity"),
				"want", nextSample, "got", blk.SampleStart)
		}
		nextSample = blk.SampleStart + blk.SampleCount
	}
	out.AudioBlocks = len(blocks)
	out.SampleSpan = nextSample - blocks[0].SampleStart
	// A/V sync: match each audio block to the frame sharing its PTS, rather
	// than assuming identical window numbering across tracks.
	frameByPTS := map[string]*demux.Record{}
	for _, f := range refFrames {
		frameByPTS[f.PTS.String()] = f
	}
	for _, blk := range blocks {
		f, ok := frameByPTS[blk.PTS.String()]
		if !ok {
			// No frame at this exact clock: compare against the nearest frame.
			f = nearestFrame(refFrames, blk.PTS)
		}
		if f == nil {
			continue
		}
		diff, err := blk.PTS.Sub(f.PTS)
		if err != nil {
			return model.Wrap(model.CodeClock, "audio PTS subtraction", err)
		}
		ms, err := diffToMillis(diff)
		if err != nil {
			return err
		}
		if ms < 0 {
			ms = -ms
		}
		if ms > maxMs {
			maxMs = ms
		}
	}
	out.AVSyncMaxMs = maxMs
	return nil
}

func diffToMillis(d model.Rat) (float64, error) {
	// PTS ticks are 90 kHz units: ms = ticks * 1000 / 90000.
	ms, err := d.Mul(model.MustRat(1000, 90000))
	if err != nil {
		return 0, model.Wrap(model.CodeClock, "sync conversion overflow", err)
	}
	return ms.Float64(), nil
}

func equalSeqs(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
