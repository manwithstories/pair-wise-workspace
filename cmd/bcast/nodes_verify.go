package main

import (
	"context"
	"math"

	"bcast/internal/audio"
	"bcast/internal/fault"
	"bcast/internal/manifest"
)

// verifyFile is the machine-readable result of the final re-parse check.
type verifyFile struct {
	TargetKbps         int      `json:"target_kbps"`
	ActualKbps         float64  `json:"actual_kbps"`
	BitrateDeltaPct    float64  `json:"bitrate_delta_pct"`
	LUFSI              float64  `json:"lufs_i"`
	TruePeakDBTP       float64  `json:"true_peak_dbtp"`
	ClippedSamples     int64    `json:"clipped_samples"`
	ManifestMaxErrorUs int64    `json:"manifest_max_error_us"`
	AudioSamples       int64    `json:"audio_samples"`
	DecodedSamples     int64    `json:"decoded_samples"`
	Mismatches         []string `json:"mismatches,omitempty"`
}

// nodeManifest writes the delivery manifest from the mux and audio stats.
func nodeManifest(o pipelineOpts, p paths) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		var ms muxStats
		if err := readJSON(p.muxStats, &ms); err != nil {
			return "", err
		}
		var st audio.Stats
		if err := readJSON(p.audioStats, &st); err != nil {
			return "", err
		}
		hash, err := hashFile(p.outputTS)
		if err != nil {
			return "", fault.Wrap(fault.KindIO, "manifest", err, "hash output")
		}
		keys, err := contentKeys(o)
		if err != nil {
			return "", err
		}
		m := &manifest.Manifest{
			Version:        1,
			ContentKey:     keys["manifest"],
			Tracks:         ms.Tracks,
			DurationUs:     ms.DurationUs,
			AudioSamples:   st.SamplesOut,
			TargetKbps:     o.targetKbps,
			ActualKbps:     ms.ActualKbps,
			LUFSI:          st.LUFSI,
			TruePeakDBTP:   st.TruePeakDBTP,
			ClippedSamples: st.ClippedSamples,
			SHA256:         hash,
		}
		if err := manifest.Write(p.manifestJSON, m); err != nil {
			return "", err
		}
		return hashFile(p.manifestJSON)
	}
}

// nodeVerify re-parses the packaged output and checks every acceptance
// metric against the manifest.
func nodeVerify(o pipelineOpts, p paths) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		m, err := manifest.Load(p.manifestJSON)
		if err != nil {
			return "", err
		}
		// Re-parse the packaged output independently.
		reparsed, err := probeContainer(p.outputTS)
		if err != nil {
			return "", err
		}
		got := &manifest.Manifest{Tracks: reparsed.Tracks, DurationUs: reparsed.DurationUs}
		maxErrUs, mismatches := manifest.Compare(m, got)

		// Re-measure loudness on the decoded output audio.
		pcm, err := decodeAudioToPCM(p.outputTS, reparsed.AudioIndex, false)
		if err != nil {
			return "", err
		}
		vf := verifyFile{
			TargetKbps:         m.TargetKbps,
			ActualKbps:         m.ActualKbps,
			LUFSI:              audio.IntegratedLoudness(pcm.Samples, pcm.Channels),
			TruePeakDBTP:       audio.TruePeak(pcm.Samples, pcm.Channels),
			ManifestMaxErrorUs: maxErrUs,
			AudioSamples:       m.AudioSamples,
			DecodedSamples:     pcm.Frames(),
			Mismatches:         mismatches,
		}
		vf.BitrateDeltaPct = math.Abs(vf.ActualKbps-float64(vf.TargetKbps)) / float64(vf.TargetKbps) * 100
		for _, s := range pcm.Samples {
			if math.Abs(s) >= 1.0 {
				vf.ClippedSamples++
			}
		}

		// Acceptance thresholds.
		fail := func(format string, args ...any) (string, error) {
			_ = writeJSONAtomic(p.verifyJSON, vf)
			return "", fault.New(fault.KindManifestMismatch, "verify", -1, -1,
				sprintf(format, args...))
		}
		if vf.BitrateDeltaPct > 5.0 {
			return fail("bitrate delta %.2f%% exceeds 5%%", vf.BitrateDeltaPct)
		}
		if math.Abs(vf.LUFSI-(-23.0)) > 0.5 {
			return fail("loudness %.2f LUFS outside -23±0.5", vf.LUFSI)
		}
		if vf.TruePeakDBTP > -1.0 {
			return fail("true peak %.2f dBTP above -1.0", vf.TruePeakDBTP)
		}
		if vf.ClippedSamples != 0 {
			return fail("%d clipped samples", vf.ClippedSamples)
		}
		if vf.ManifestMaxErrorUs > 21 {
			return fail("manifest timing error %d us exceeds 21", vf.ManifestMaxErrorUs)
		}
		if d := vf.DecodedSamples - vf.AudioSamples; d < 0 {
			d = -d
			if d > 2048 {
				return fail("sample count drift %d", d)
			}
		}
		if len(mismatches) > 0 {
			return fail("manifest mismatches: %v", mismatches)
		}
		if err := writeJSONAtomic(p.verifyJSON, vf); err != nil {
			return "", fault.Wrap(fault.KindIO, "verify", err, "write verify")
		}
		return hashFile(p.verifyJSON)
	}
}
