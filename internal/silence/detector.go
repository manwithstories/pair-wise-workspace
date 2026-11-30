// Package silence finds silent stretches in decoded audio. Missing samples are
// reported as unknown duration and never counted as silence, so a dropped audio
// region cannot masquerade as a quiet one.
package silence

import (
	"math"
	"sort"

	"archivectl/internal/media"
)

// Config controls the RMS threshold and required silence duration.
type Config struct {
	ThresholdDBFS float64 // silence when RMS is below this level (dBFS)
	MinDurationMS int     // a run must last at least this long to be reported
}

// DefaultConfig uses -45 dBFS over 500 ms.
func DefaultConfig() Config { return Config{ThresholdDBFS: -45, MinDurationMS: 500} }

// Silence is a half open silent interval on the unified timeline.
type Silence struct {
	FromUS     int64   `json:"from_us"`
	ToUS       int64   `json:"to_us"`
	DurationMS int64   `json:"duration_ms"`
	MinRMSDBFS float64 `json:"min_rms_dbfs"`
}

// Result summarises a detection pass.
type Result struct {
	Silences      []Silence `json:"silences"`
	SilenceMS     int64     `json:"silence_ms"`
	UnknownMS     int64     `json:"unknown_ms"`
	AnalyzedMS    int64     `json:"analyzed_ms"`
	Frames        int       `json:"frames"`
	MissingFrames int       `json:"missing_frames"`
}

// Detector consumes audio elements in timestamp order.
type Detector struct {
	cfg    Config
	spec   media.AudioSpec
	frames []frame
	cached []Silence
}

type frame struct {
	fromUS, toUS int64
	rms          float64
	missing      bool
}

// New builds a detector for the given analysis format.
func New(cfg Config, spec media.AudioSpec) *Detector {
	if cfg.MinDurationMS <= 0 {
		cfg.MinDurationMS = 500
	}
	if cfg.ThresholdDBFS >= 0 {
		cfg.ThresholdDBFS = -45
	}
	return &Detector{cfg: cfg, spec: spec}
}

// Push adds one decoded audio element.
func (d *Detector) Push(e media.AudioElement) {
	fr := frame{fromUS: e.PTS, missing: e.Missing}
	if e.Missing || len(e.Data) == 0 {
		fr.toUS = e.PTS + int64(e.Samples)*1_000_000/int64(d.spec.SampleRate)
		d.frames = append(d.frames, fr)
		return
	}
	fr.toUS = e.PTS + int64(e.Samples)*1_000_000/int64(d.spec.SampleRate)
	fr.rms = rmsDBFS(e.Data)
	d.frames = append(d.frames, fr)
}

// rmsDBFS computes the RMS of interleaved samples in dBFS (0 dBFS is full scale).
func rmsDBFS(data []float32) float64 {
	if len(data) == 0 {
		return math.Inf(-1)
	}
	var sum float64
	for _, v := range data {
		f := float64(v)
		sum += f * f
	}
	mean := sum / float64(len(data))
	if mean <= 0 {
		return math.Inf(-1)
	}
	return 10 * math.Log10(mean)
}

// Finish analyses the collected frames.
func (d *Detector) Finish() Result {
	sort.SliceStable(d.frames, func(i, j int) bool { return d.frames[i].fromUS < d.frames[j].fromUS })
	res := Result{Frames: len(d.frames)}
	var run []frame
	flush := func() {
		if len(run) == 0 {
			return
		}
		from := run[0].fromUS
		to := run[len(run)-1].toUS
		minRMS := math.Inf(1)
		for _, f := range run {
			if f.rms < minRMS {
				minRMS = f.rms
			}
		}
		run = nil
		if to-from < int64(d.cfg.MinDurationMS)*1000 {
			return
		}
		s := Silence{FromUS: from, ToUS: to, DurationMS: (to - from) / 1000}
		if math.IsInf(minRMS, -1) {
			s.MinRMSDBFS = -120
		} else {
			s.MinRMSDBFS = math.Round(minRMS*100) / 100
		}
		res.Silences = append(res.Silences, s)
	}
	for _, f := range d.frames {
		if f.missing {
			res.MissingFrames++
			res.UnknownMS += (f.toUS - f.fromUS) / 1000
			flush()
			continue
		}
		res.AnalyzedMS += (f.toUS - f.fromUS) / 1000
		if f.rms < d.cfg.ThresholdDBFS {
			run = append(run, f)
		} else {
			flush()
		}
	}
	flush()
	for _, s := range res.Silences {
		res.SilenceMS += s.DurationMS
	}
	d.cached = res.Silences
	return res
}

// MergeSilences combines adjacent or overlapping intervals from multiple
// detectors for the manifest.
func MergeSilences(in []Silence) []Silence {
	if len(in) == 0 {
		return nil
	}
	sort.Slice(in, func(i, j int) bool { return in[i].FromUS < in[j].FromUS })
	out := []Silence{in[0]}
	for _, s := range in[1:] {
		last := &out[len(out)-1]
		if s.FromUS <= last.ToUS {
			if s.ToUS > last.ToUS {
				last.ToUS = s.ToUS
			}
			last.DurationMS = (last.ToUS - last.FromUS) / 1000
			if s.MinRMSDBFS < last.MinRMSDBFS {
				last.MinRMSDBFS = s.MinRMSDBFS
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

// SilencesFor returns the silences overlapping a half open time range. It is
// valid after Finish.
func (d *Detector) SilencesFor(fromUS, toUS int64) []Silence {
	if fromUS >= toUS {
		return nil
	}
	var out []Silence
	for _, s := range d.cached {
		if s.ToUS <= fromUS || s.FromUS >= toUS {
			continue
		}
		clip := s
		if clip.FromUS < fromUS {
			clip.FromUS = fromUS
		}
		if clip.ToUS > toUS {
			clip.ToUS = toUS
		}
		clip.DurationMS = (clip.ToUS - clip.FromUS) / 1000
		out = append(out, clip)
	}
	return out
}

// Refresh recomputes the result cache so SilencesFor can answer during a run.
func (d *Detector) Refresh() { d.cached = d.Finish().Silences }
