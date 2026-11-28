package normalize

import (
	"math"
	"testing"

	"relay/internal/clock"
	"relay/internal/fault"
	"relay/internal/wavio"
)

func cfg(layout ...string) Config {
	return Config{Layout: layout, SilenceFill: 0}
}

// blocksFrom is a test helper that slices a full interleaved buffer into
// blocks of nFrames, using the shared clock for relay starts.
func blocksFrom(rate clock.Rate, chans, total int, samples []float64, nFrames int) []wavio.Block {
	var out []wavio.Block
	for start := 0; start < total; start += nFrames {
		f := nFrames
		if start+f > total {
			f = total - start
		}
		relay := rate.Scale(int64(start))
		out = append(out, wavio.Block{
			StartFrame: int64(start),
			RelayStart: relay,
			Frames:     f,
			Channels:   chans,
			Samples:    append([]float64(nil), samples[start*chans:(start+f)*chans]...),
		})
	}
	return out
}

func sineInput(rate int, chans, total int, freq, amp float64) []float64 {
	out := make([]float64, total*chans)
	for i := 0; i < total; i++ {
		v := amp * math.Sin(2*math.Pi*freq*float64(i)/float64(rate))
		for c := 0; c < chans; c++ {
			out[i*chans+c] = v
		}
	}
	return out
}

func runStream(t *testing.T, s *Stream, blocks []wavio.Block) ([]wavio.Block, int64) {
	t.Helper()
	var out []wavio.Block
	var frames int64
	for _, b := range blocks {
		got, err := s.Push(b)
		if err != nil {
			t.Fatalf("push at %d: %v", b.StartFrame, err)
		}
		for _, g := range got {
			if g.Frames != len(g.Samples)/g.Channels {
				t.Fatalf("frame/sample mismatch %d vs %d", g.Frames, len(g.Samples)/g.Channels)
			}
			out = append(out, g)
			frames += int64(g.Frames)
		}
	}
	return out, frames
}

func TestBlockSplittingDoesNotChangeOutput(t *testing.T) {
	rates := []int{44100, 48000, 32000, 22050, 96000}
	for _, rate := range rates {
		total := rate / 2 // 0.5 s
		input := sineInput(rate, 2, total, 997, 0.5)
		var results [][]float64
		for _, split := range []int{total, 257, 1000} {
			s, err := New(cfg("L", "R"), clock.Rate(rate), 2)
			if err != nil {
				t.Fatal(err)
			}
			blocks := blocksFrom(clock.Rate(rate), 2, total, input, split)
			out, frames := runStream(t, s, blocks)
			wantFrames := int64(clock.RelayRate) * int64(total) / int64(rate)
			if frames != wantFrames {
				t.Fatalf("rate %d split %d: %d frames, clock implies %d", rate, split, frames, wantFrames)
			}
			var joined []float64
			for _, b := range out {
				joined = append(joined, b.Samples...)
			}
			results = append(results, joined)
		}
		base := results[0]
		for i, other := range results[1:] {
			if len(other) != len(base) {
				t.Fatalf("rate %d split case %d: length %d vs %d", rate, i+1, len(other), len(base))
			}
			for j := range base {
				if math.Abs(base[j]-other[j]) > 1e-12 {
					t.Fatalf("rate %d split case %d: sample %d differs %.17g vs %.17g", rate, i+1, j, base[j], other[j])
				}
			}
		}
	}
}

func TestResampledSineFrequencyPreserved(t *testing.T) {
	const rate = 44100
	const freq = 1000.0
	total := rate / 4
	input := sineInput(rate, 1, total, freq, 0.5)
	s, err := New(Config{Layout: []string{"M"}, TargetLoudnessDBFS: -18, PeakCeilingDBFS: -1}, clock.Rate(rate), 1)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := runStream(t, s, blocksFrom(clock.Rate(rate), 1, total, input, 512))
	var joined []float64
	for _, b := range out {
		joined = append(joined, b.Samples...)
	}
	if len(joined) < 4800 {
		t.Fatalf("not enough output: %d", len(joined))
	}
	// Skip the first 20 ms (filter warm-up) and measure the dominant period.
	seg := joined[960:4800]
	var crossings int
	var first, last int
	for i := 1; i < len(seg); i++ {
		if seg[i-1] < 0 && seg[i] >= 0 {
			crossings++
			if first == 0 {
				first = i
			}
			last = i
		}
	}
	if crossings < 3 {
		t.Fatalf("too few zero crossings: %d", crossings)
	}
	periodFrames := float64(last-first) / float64(crossings-1)
	gotFreq := float64(clock.RelayRate) / periodFrames
	if math.Abs(gotFreq-freq) > 5 {
		t.Fatalf("frequency %.1f Hz, want %.1f", gotFreq, freq)
	}

	// Channel mapping to fill must be silent while mapped channel is not.
	s2, _ := New(Config{Layout: []string{"L", "R", "C", "LFE"}, SilenceFill: 0.25}, clock.Rate(48000), 2)
	out2, _ := runStream(t, s2, blocksFrom(48000, 2, 480, sineInput(48000, 2, 480, 440, 0.3), 240))
	for _, b := range out2 {
		for i := 0; i < b.Frames; i++ {
			if got := b.Samples[i*4+2]; got != 0.25 {
				t.Fatalf("silence fill = %v, want 0.25", got)
			}
			if got := b.Samples[i*4+3]; got != 0.25 {
				t.Fatalf("silence fill = %v, want 0.25", got)
			}
		}
	}
}

func TestLoudnessTargetAndPeakCeiling(t *testing.T) {
	const rate = 48000
	// Quiet stereo sine: -40 dBFS amplitude.
	input := sineInput(rate, 2, rate/2, 440, 0.01)
	s, err := New(Config{Layout: []string{"L", "R"}}, clock.Rate(rate), 2)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := runStream(t, s, blocksFrom(clock.Rate(rate), 2, rate/2, input, 480))
	var sq float64
	var peak float64
	var n int
	for _, b := range out {
		for _, v := range b.Samples {
			sq += v * v
			n++
			if a := math.Abs(v); a > peak {
				peak = a
			}
		}
	}
	rmsDB := 10 * math.Log10(sq/float64(n))
	peakDB := 20 * math.Log10(peak)
	if math.Abs(rmsDB-(-18)) > 1.5 {
		t.Fatalf("integrated loudness %.2f dBFS, want near -18", rmsDB)
	}
	if peakDB > -1+1e-9 {
		t.Fatalf("peak %.2f dBFS exceeds -1 dBFS ceiling", peakDB)
	}

	// A loud square-ish signal must be capped at the ceiling without clipping
	// artefacts above it.
	loud := sineInput(rate, 1, rate/4, 440, 0.95)
	s2, _ := New(cfg("M"), clock.Rate(rate), 1)
	out2, _ := runStream(t, s2, blocksFrom(clock.Rate(rate), 1, rate/4, loud, 512))
	for _, b := range out2 {
		for _, v := range b.Samples {
			if math.Abs(v) > math.Pow(10, -1.0/20)+1e-9 {
				t.Fatalf("peak %v over ceiling", v)
			}
		}
	}
}

func TestSilenceIsNotAmplified(t *testing.T) {
	const rate = 48000
	silent := make([]float64, rate/10*2)
	s, err := New(cfg("L", "R"), clock.Rate(rate), 2)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := runStream(t, s, blocksFrom(clock.Rate(rate), 2, rate/10, silent, 480))
	for _, b := range out {
		for _, v := range b.Samples {
			if v != 0 {
				t.Fatalf("silent input produced %v", v)
			}
		}
	}
	st := s.Stats()
	if st.AppliedGainDB != 0 {
		t.Fatalf("silence was amplified: gain %.2f dB", st.AppliedGainDB)
	}
	// Near-silent noise (well below the floor) must also stay put.
	tiny := make([]float64, 480*2)
	for i := range tiny {
		tiny[i] = 1e-9 * float64(i%3-1)
	}
	s2, _ := New(cfg("L", "R"), clock.Rate(rate), 2)
	out2, _ := runStream(t, s2, blocksFrom(clock.Rate(rate), 2, 480, tiny, 480))
	for _, b := range out2 {
		for _, v := range b.Samples {
			if math.Abs(v) > 1e-8 {
				t.Fatalf("noise floor amplified to %v", v)
			}
		}
	}
}

func TestRejectsBadConfiguration(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		ch   int
	}{
		{"more input than layout", cfg("M"), 2},
		{"duplicate layout", cfg("L", "L"), 1},
		{"empty layout", Config{}, 1},
		{"too many channels", cfg("1", "2", "3", "4", "5", "6", "7", "8", "9"), 1},
	}
	for _, tc := range cases {
		if _, err := New(tc.cfg, 48000, tc.ch); err == nil || fault.ExitCode(err) != 2 {
			t.Fatalf("%s: want usage error, got %v", tc.name, err)
		}
	}
}

func TestRejectsNonContiguousBlocks(t *testing.T) {
	s, _ := New(cfg("M"), 48000, 1)
	if _, err := s.Push(wavio.Block{StartFrame: 5, RelayStart: 5, Frames: 1, Channels: 1, Samples: []float64{0}}); err == nil {
		t.Fatal("expected boundary error")
	} else if fault.CodeOf(err) != string(fault.CodeBoundaryMismatch) {
		t.Fatalf("code %s", fault.CodeOf(err))
	}
}
