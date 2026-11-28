// Package normalize turns decoded PCM blocks into relay-rate blocks: it maps
// the source channel layout onto the configured output layout, resamples to
// the 48 kHz relay rate with a streaming polyphase FIR that keeps its state
// across blocks, and applies a loudness/peak controller.
package normalize

import (
	"math"
	"strings"

	"relay/internal/clock"
	"relay/internal/fault"
	"relay/internal/wavio"
)

// TapsPerPhase is the FIR length expressed in input samples per output phase.
const TapsPerPhase = 12

// Config is the media engineer's specification for one relay stream.
type Config struct {
	Layout             []string // output channel labels, 1..8 entries
	SilenceFill        float64  // deterministic value for unmapped channels
	TargetLoudnessDBFS float64  // integrated RMS target, default -18
	PeakCeilingDBFS    float64  // hard peak limit, default -1
	MaxGainDB          float64  // loudness gain cap, default +24 dB
	silenceFloor       float64
}

// Stats reports controller state after processing.
type Stats struct {
	InFrames      int64
	OutFrames     int64
	IntegratedDB  float64
	AppliedGainDB float64
	PeakDB        float64
}

// Stream is a stateful normalizer for one input rate and channel count.
// Output is emitted in fixed windows of clock.KeyframeEvery relay frames, so
// the result depends only on the sample stream and never on how the caller
// splits its input into blocks.
type Stream struct {
	cfg      Config
	inRate   clock.Rate
	inCh     int
	outCh    int
	up, down int64
	taps     [][]float64 // per phase [TapsPerPhase], DC-normalised
	hist     [][]float64 // per out channel, last TapsPerPhase inputs
	inTotal  int64

	pending     []float64 // interleaved window buffer, outCh columns
	pendingFrom int64     // relay frame of pending[0]
	cumSq       float64   // cumulative pre-gain mono power
	cumCount    int64
	peakSeen    float64
	emitted     int64
	appliedGain float64
}

// New validates cfg and builds a normalizer.
func New(cfg Config, inRate clock.Rate, inChannels int) (*Stream, error) {
	if !inRate.Valid() {
		return nil, fault.New(fault.ClassUsage, fault.CodeSampleRate, "normalize.new", "invalid input rate")
	}
	if inChannels < 1 || inChannels > 8 {
		return nil, fault.New(fault.ClassUsage, fault.CodeChannels, "normalize.new", "input channel count must be 1..8")
	}
	if len(cfg.Layout) < 1 || len(cfg.Layout) > 8 {
		return nil, fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "normalize.new", "layout must have 1..8 channels")
	}
	if inChannels > len(cfg.Layout) {
		return nil, fault.New(fault.ClassUsage, fault.CodeChannels, "normalize.new",
			"input has more channels than the configured layout")
	}
	seen := map[string]bool{}
	for _, l := range cfg.Layout {
		l = strings.TrimSpace(l)
		if l == "" {
			return nil, fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "normalize.new", "empty channel label")
		}
		if seen[l] {
			return nil, fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "normalize.new", "duplicate channel label "+l)
		}
		seen[l] = true
	}
	if math.Abs(cfg.SilenceFill) > 1 {
		return nil, fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "normalize.new", "silence fill outside [-1,1]")
	}
	if cfg.TargetLoudnessDBFS == 0 {
		cfg.TargetLoudnessDBFS = -18
	}
	if cfg.PeakCeilingDBFS == 0 {
		cfg.PeakCeilingDBFS = -1
	}
	if cfg.MaxGainDB == 0 {
		cfg.MaxGainDB = 24
	}
	// The fill is a deterministic constant, so it cannot be allowed above the
	// hard peak ceiling: that would put unmapped channels over -1 dBFS on
	// every window.
	if ceiling := math.Pow(10, cfg.PeakCeilingDBFS/20); math.Abs(cfg.SilenceFill) > ceiling {
		return nil, fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "normalize.new",
			"silence fill magnitude exceeds the peak ceiling")
	}
	cfg.silenceFloor = 1e-6 // ~ -120 dBFS RMS: below this never amplify

	up := int64(clock.RelayRate) / gcd(int64(clock.RelayRate), int64(inRate))
	down := int64(inRate) / gcd(int64(clock.RelayRate), int64(inRate))
	s := &Stream{cfg: cfg, inRate: inRate, inCh: inChannels, outCh: len(cfg.Layout),
		up: up, down: down}
	s.taps = designPhases(up, down)
	s.hist = make([][]float64, s.outCh)
	for c := range s.hist {
		s.hist[c] = make([]float64, TapsPerPhase)
	}
	s.pending = make([]float64, 0, clock.KeyframeEvery*int64(s.outCh))
	return s, nil
}

// OutputChannels returns the configured layout size.
func (s *Stream) OutputChannels() int { return s.outCh }

// Layout returns the configured labels.
func (s *Stream) Layout() []string { return append([]string(nil), s.cfg.Layout...) }

// Push normalizes one decoded block and returns every completed 100 ms window.
// A partial window is retained until the next Push or Flush.
func (s *Stream) Push(b wavio.Block) ([]wavio.Block, error) {
	if b.Channels != s.inCh {
		return nil, fault.New(fault.ClassInvariant, fault.CodeChannels, "normalize.push",
			"block channel count does not match stream")
	}
	if b.StartFrame != s.inTotal {
		return nil, fault.New(fault.ClassInvariant, fault.CodeBoundaryMismatch, "normalize.push",
			"non-contiguous source block").WithFrame(b.StartFrame)
	}
	wantRelay := s.inRate.Scale(s.inTotal)
	if b.RelayStart != wantRelay {
		return nil, fault.New(fault.ClassInvariant, fault.CodeBoundaryMismatch, "normalize.push",
			"block relay start disagrees with shared clock").WithFrame(b.RelayStart)
	}
	n := int64(b.Frames)
	total := s.inTotal + n
	outStart := s.inRate.Scale(s.inTotal)
	outEnd := s.inRate.Scale(total)
	if outEnd < outStart {
		return nil, fault.New(fault.ClassInvariant, fault.CodeClockRegression, "normalize.push", "relay frame count regressed")
	}
	outFrames := int(outEnd - outStart)

	// Build the per-output-channel input view: mapped channels take the
	// matching source channel, the rest carry the deterministic fill value.
	view := make([][]float64, s.outCh)
	fill := s.cfg.SilenceFill
	for c := 0; c < s.outCh; c++ {
		col := make([]float64, int(n))
		if c < s.inCh {
			for i := int64(0); i < n; i++ {
				col[i] = b.Samples[i*int64(s.inCh)+int64(c)]
			}
		} else {
			for i := range col {
				col[i] = fill
			}
		}
		view[c] = col
	}

	var done []wavio.Block
	for k := 0; k < outFrames; k++ {
		o := outStart + int64(k)
		phase := int((o * s.down) % s.up)
		// pos is the newest input sample this output frame depends on,
		// relative to the start of the current block. Taps run backwards
		// through this block and then through the retained history.
		pos := (o*s.down)/s.up - s.inTotal
		for c := 0; c < s.outCh; c++ {
			coef := s.taps[phase]
			var acc float64
			for t := 0; t < TapsPerPhase; t++ {
				if idx := pos - int64(t); idx >= 0 {
					acc += coef[t] * view[c][idx]
				} else {
					acc += coef[t] * s.hist[c][int64(TapsPerPhase)+idx]
				}
			}
			s.pending = append(s.pending, acc)
		}
		if len(s.pending) == cap(s.pending) {
			blk, err := s.closeWindow(s.pendingFrom)
			if err != nil {
				return nil, err
			}
			done = append(done, blk)
			s.pendingFrom = blk.RelayStart + int64(blk.Frames)
		}
	}

	for c := 0; c < s.outCh; c++ {
		ext := make([]float64, 0, TapsPerPhase+int(n))
		ext = append(ext, s.hist[c]...)
		ext = append(ext, view[c]...)
		copy(s.hist[c], ext[len(ext)-TapsPerPhase:])
	}
	s.inTotal = total
	return done, nil
}

// Flush emits the final partial window, if any, and finalises statistics.
func (s *Stream) Flush() ([]wavio.Block, error) {
	if len(s.pending) == 0 {
		return nil, nil
	}
	blk, err := s.closeWindow(s.pendingFrom)
	if err != nil {
		return nil, err
	}
	return []wavio.Block{blk}, nil
}

// Stats reports measured loudness and the applied gain of the last window.
func (s *Stream) Stats() Stats {
	integrated := math.Inf(-1)
	if s.cumCount > 0 {
		integrated = toDB(math.Sqrt(s.cumSq / float64(s.cumCount)))
	}
	return Stats{
		InFrames:      s.inTotal,
		OutFrames:     s.emitted + int64(len(s.pending)/s.outCh),
		IntegratedDB:  integrated,
		AppliedGainDB: s.appliedGain,
		PeakDB:        toDB(s.peakSeen),
	}
}

// closeWindow applies the loudness gain and peak ceiling to the buffered
// window and returns it as a relay block.
func (s *Stream) closeWindow(from int64) (wavio.Block, error) {
	ch := s.outCh
	frames := len(s.pending) / ch
	var monoSum float64
	for i := 0; i < frames; i++ {
		var sum float64
		for c := 0; c < s.inCh; c++ {
			sum += s.pending[i*ch+c]
		}
		v := sum / float64(s.inCh)
		monoSum += v * v
	}
	rms := 0.0
	if frames > 0 {
		rms = math.Sqrt(monoSum / float64(frames))
	}
	gain := 1.0
	if rms > s.cfg.silenceFloor {
		gain = math.Pow(10, (s.cfg.TargetLoudnessDBFS-toDB(rms))/20)
		if maxGain := math.Pow(10, s.cfg.MaxGainDB/20); gain > maxGain {
			gain = maxGain
		}
	}
	if math.IsNaN(gain) || math.IsInf(gain, 0) || gain < 0 {
		return wavio.Block{}, fault.New(fault.ClassInvariant, fault.CodeLoudness, "normalize.loudness", "non-finite gain")
	}
	ceiling := math.Pow(10, s.cfg.PeakCeilingDBFS/20)
	var peak float64
	for i := 0; i < frames; i++ {
		for c := 0; c < s.inCh; c++ {
			j := i*ch + c
			s.pending[j] *= gain
			if a := math.Abs(s.pending[j]); a > peak {
				peak = a
			}
		}
	}
	if peak > ceiling && peak > 0 {
		scale := ceiling / peak
		for i := 0; i < frames; i++ {
			for c := 0; c < s.inCh; c++ {
				s.pending[i*ch+c] *= scale
			}
		}
		gain *= scale
	}
	for _, v := range s.pending {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return wavio.Block{}, fault.New(fault.ClassInvariant, fault.CodeLoudness, "normalize.loudness", "non-finite sample")
		}
		if a := math.Abs(v); a > s.peakSeen {
			s.peakSeen = a
		}
	}
	s.cumSq += monoSum
	s.cumCount += int64(frames)
	s.appliedGain = toDB(gain)
	s.emitted += int64(frames)
	blk := wavio.Block{
		StartFrame: from,
		RelayStart: from,
		Frames:     frames,
		Channels:   ch,
		Samples:    s.pending,
	}
	s.pending = make([]float64, 0, clock.KeyframeEvery*int64(ch))
	s.pendingFrom = from + int64(frames)
	return blk, nil
}

func toDB(v float64) float64 {
	if v <= 0 {
		return math.Inf(-1)
	}
	return 20 * math.Log10(v)
}

// designPhases builds the polyphase windowed-sinc kernel and normalises each
// phase to unity DC gain so block boundaries cannot step in level.
func designPhases(up, down int64) [][]float64 {
	n := int(up) * TapsPerPhase
	center := float64(n-1) / 2
	fc := 0.5 * math.Min(1, float64(up)/float64(down)) / float64(up)
	half := make([]float64, n)
	for j := 0; j < n; j++ {
		x := float64(j) - center
		sinc := 2 * fc * sinc(2*fc*x)
		w := 0.5 - 0.5*math.Cos(2*math.Pi*float64(j)/float64(n-1))
		half[j] = sinc * w
	}
	phases := make([][]float64, int(up))
	for p := 0; p < int(up); p++ {
		coef := make([]float64, TapsPerPhase)
		sum := 0.0
		for t := 0; t < TapsPerPhase; t++ {
			coef[t] = half[p+t*int(up)]
			sum += coef[t]
		}
		if math.Abs(sum) < 1e-12 {
			coef[0] = 1
		} else {
			for t := range coef {
				coef[t] /= sum
			}
		}
		phases[p] = coef
	}
	return phases
}

func sinc(x float64) float64 {
	if math.Abs(x) < 1e-12 {
		return 1
	}
	return math.Sin(math.Pi*x) / (math.Pi * x)
}

func gcd(a, b int64) int64 {
	for b != 0 {
		a, b = b, a%b
	}
	if a < 0 {
		return -a
	}
	return a
}
