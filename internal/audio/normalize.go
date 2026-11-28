// Package audio normalizes programme loudness: resampling to 48 kHz,
// channel-layout unification to stereo, and two-pass EBU R128 gain control
// to -23 LUFS with a true-peak ceiling.
package audio

import (
	"math"

	"bcast/internal/fault"
)

// PCM is interleaved float64 samples at Rate Hz with Channels channels.
type PCM struct {
	Rate     int
	Channels int
	Samples  []float64
}

// Frames returns the number of per-channel sample frames.
func (p *PCM) Frames() int64 {
	if p.Channels == 0 {
		return 0
	}
	return int64(len(p.Samples) / p.Channels)
}

// Stats reports everything the audio engineer needs to sign off a batch.
type Stats struct {
	InputRate      int     `json:"input_rate"`
	InputChannels  int     `json:"input_channels"`
	OutputRate     int     `json:"output_rate"`
	OutputChannels int     `json:"output_channels"`
	MissingChannel bool    `json:"missing_channel"`
	SilenceRatio   float64 `json:"silence_ratio"`
	ClippedSamples int64   `json:"clipped_samples"`
	LUFSI          float64 `json:"lufs_i"`
	TruePeakDBTP   float64 `json:"true_peak_dbtp"`
	GainDB         float64 `json:"gain_db"`
	SamplesOut     int64   `json:"samples_out"`
}

const (
	// OutRate is the house sample rate.
	OutRate = 48000
	// OutChannels is the house channel count (stereo).
	OutChannels = 2
	// silenceFloor is the -60 dBFS amplitude threshold.
	silenceFloor = 1e-3
	// clipLevel is the full-scale clipping threshold.
	clipLevel = 1.0
)

// Normalize runs the two-pass EBU R128 workflow: measure integrated
// loudness, compute the gain to targetLUFS capped so the true peak stays at
// or below maxTruePeakDBTP, apply it, then re-measure for the report.
func Normalize(in *PCM, targetLUFS, maxTruePeakDBTP float64) (*PCM, Stats, error) {
	if in.Channels < 1 || in.Rate <= 0 {
		return nil, Stats{}, fault.New(fault.KindCorrupt, "audio-normalize", -1, -1,
			"pcm must have a positive rate and channel count")
	}
	st := Stats{
		InputRate: in.Rate, InputChannels: in.Channels,
		OutputRate: OutRate, OutputChannels: OutChannels,
	}

	// Channel-layout unification.
	work := in
	if in.Channels == 1 {
		st.MissingChannel = true
		work = &PCM{Rate: in.Rate, Channels: 2, Samples: make([]float64, 2*len(in.Samples))}
		for i, v := range in.Samples {
			work.Samples[2*i], work.Samples[2*i+1] = v, v
		}
	} else if in.Channels > 2 {
		w := &PCM{Rate: in.Rate, Channels: 2, Samples: make([]float64, 2*in.Frames())}
		for i := int64(0); i < in.Frames(); i++ {
			w.Samples[2*i] = in.Samples[int64(in.Channels)*i]
			w.Samples[2*i+1] = in.Samples[int64(in.Channels)*i+1]
		}
		work = w
	}
	// A stereo pair with one dead channel is reported as a missing channel.
	if !st.MissingChannel && channelSilent(work.Samples, 2, 1) != channelSilent(work.Samples, 2, 0) {
		st.MissingChannel = true
	}

	// Resample to the house rate (no-op when already there).
	resampled, err := Resample(work, OutRate)
	if err != nil {
		return nil, Stats{}, err
	}

	// Silence statistics on the resampled signal.
	var silent int64
	for _, v := range resampled.Samples {
		if math.Abs(v) < silenceFloor {
			silent++
		}
	}
	if len(resampled.Samples) > 0 {
		st.SilenceRatio = float64(silent) / float64(len(resampled.Samples))
	}

	// Pass 1: measure.
	measured := IntegratedLoudness(resampled.Samples, OutChannels)
	tp := TruePeak(resampled.Samples, OutChannels)
	gain := targetLUFS - measured
	if math.IsInf(measured, -1) {
		gain = 0 // full silence: nothing meaningful to amplify
	}
	if tp+gain > maxTruePeakDBTP {
		gain = maxTruePeakDBTP - tp // true-peak ceiling wins
	}
	st.GainDB = gain

	// Pass 2: apply and verify.
	g := math.Pow(10, gain/20)
	out := &PCM{Rate: OutRate, Channels: OutChannels, Samples: make([]float64, len(resampled.Samples))}
	for i, v := range resampled.Samples {
		out.Samples[i] = v * g
	}
	st.LUFSI = IntegratedLoudness(out.Samples, OutChannels)
	st.TruePeakDBTP = TruePeak(out.Samples, OutChannels)
	for _, v := range out.Samples {
		if math.Abs(v) >= clipLevel {
			st.ClippedSamples++
		}
	}
	st.SamplesOut = out.Frames()
	return out, st, nil
}

// channelSilent reports whether channel ch is entirely below the silence
// floor.
func channelSilent(pcm []float64, channels, ch int) bool {
	if channels <= ch {
		return true
	}
	for i := ch; i < len(pcm); i += channels {
		if math.Abs(pcm[i]) >= silenceFloor {
			return false
		}
	}
	return true
}
