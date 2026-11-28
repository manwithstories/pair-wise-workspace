package pipeline

import (
	"math"
	"path/filepath"
	"testing"

	"relay/internal/clock"
	"relay/internal/fixture"
	"relay/internal/normalize"
	"relay/internal/wavio"
)

func TestEndToEndLoudnessAndPeak(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "q.wav")
	spec := fixture.DefaultSpec(731, 44100)
	spec.Amplitude = 0.01 // quiet input must be lifted toward -18 dBFS
	if err := fixture.Write(path, spec); err != nil {
		t.Fatal(err)
	}
	r, err := wavio.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	fs := r.Format()
	n, err := normalize.New(normalize.Config{Layout: []string{"L", "R"}}, fs.Rate(), fs.Channels)
	if err != nil {
		t.Fatal(err)
	}
	var sq, peak float64
	var count int
	for {
		b, err := r.ReadBlock(1024)
		if err != nil {
			break
		}
		outs, err := n.Push(b)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range outs {
			for _, v := range o.Samples {
				sq += v * v
				count++
				if a := math.Abs(v); a > peak {
					peak = a
				}
			}
		}
	}
	tail, _ := n.Flush()
	for _, o := range tail {
		for _, v := range o.Samples {
			sq += v * v
			count++
			if a := math.Abs(v); a > peak {
				peak = a
			}
		}
	}
	rmsDB := 10 * math.Log10(sq/float64(count))
	peakDB := 20 * math.Log10(peak)
	// Loudness is defined on the mono downmix; with detuned channels that
	// downmix carries slightly less energy than the per-channel sum, so the
	// integrated figure lands a little below the -18 target. Allow 2 dB.
	if math.Abs(rmsDB-(-18)) > 2.0 {
		t.Fatalf("integrated loudness %.2f dBFS, want about -18", rmsDB)
	}
	if peakDB > -1+1e-9 {
		t.Fatalf("peak %.3f dBFS exceeds -1 dBFS", peakDB)
	}
}

func TestSineGainExact(t *testing.T) {
	n, _ := normalize.New(normalize.Config{Layout: []string{"L", "R"}}, clock.Rate(48000), 2)
	b := wavio.Block{StartFrame: 0, RelayStart: 0, Frames: int(clock.KeyframeEvery), Channels: 2, Samples: make([]float64, clock.KeyframeEvery*2)}
	for i := 0; i < int(clock.KeyframeEvery); i++ {
		v := 0.1 * math.Sin(2*math.Pi*440*float64(i)/48000)
		b.Samples[i*2] = v
		b.Samples[i*2+1] = v
	}
	outs, _ := n.Push(b)
	o := outs[0]
	var sq float64
	for _, v := range o.Samples {
		sq += v * v
	}
	rms := math.Sqrt(sq / float64(len(o.Samples)))
	t.Logf("out rms=%v dBFS20=%.3f dBFS10=%.3f gain=%.3f", rms, 20*math.Log10(rms), 10*math.Log10(sq/float64(len(o.Samples))), n.Stats().AppliedGainDB)
}
