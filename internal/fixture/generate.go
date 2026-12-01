// Package fixture generates deterministic normal and faulty sample media
// plus their manifests. No external files are referenced; every byte is
// derived from the seed so repeated runs are bit-identical.
package fixture

import (
	"encoding/json"
	"math"
	"math/rand"
	"os"
	"path/filepath"

	"mediad/internal/audio"
	"mediad/internal/manifest"
	"mediad/internal/mpx"
)

const (
	frameLen      = 1024
	videoFPS      = 25
	toneAmplitude = 0.4
)

// Generate writes normal.json, damaged.json and all referenced media into
// dir and returns the two manifest paths.
func Generate(dir string, seed int64) (normalPath, damagedPath string, err error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	rng := rand.New(rand.NewSource(seed))

	camA := "camA.mpx"
	camB := "camB.mpx"
	camC := "camC.mpx"
	if err := writeCamSource(filepath.Join(dir, camA), rng.Int63(), 44100, 2, 8.0, 44100, true); err != nil {
		return "", "", err
	}
	if err := writeCamSource(filepath.Join(dir, camB), rng.Int63(), 48000, 1, 7.0, 24000, true); err != nil {
		return "", "", err
	}
	if err := writeVideoOnlySource(filepath.Join(dir, camC), rng.Int63(), 6.0, 12500); err != nil {
		return "", "", err
	}
	damaged := "damaged.mpx"
	if err := writeDamagedSource(filepath.Join(dir, damaged), seed+1); err != nil {
		return "", "", err
	}

	normalPath = filepath.Join(dir, "normal.json")
	if err := writeJSON(normalPath, buildNormalManifest(dir, seed, camA, camB, camC)); err != nil {
		return "", "", err
	}
	damagedPath = filepath.Join(dir, "damaged.json")
	if err := writeJSON(damagedPath, buildDamagedManifest(dir, seed, damaged)); err != nil {
		return "", "", err
	}
	return normalPath, damagedPath, nil
}

// writeCamSource builds a video+audio mpx with a non-zero starting pts,
// sparse video keyframes and a synthetic deterministic audio tone.
func writeCamSource(path string, seed int64, sr, channels int,
	durationSec float64, startPts int64, withVideo bool) error {
	rng := rand.New(rand.NewSource(seed))
	streams := []mpx.StreamDesc{}
	if withVideo {
		streams = append(streams, mpx.StreamDesc{
			Type: mpx.StreamVideo, Channels: 0, SampleRate: 0,
			TimebaseNum: 1, TimebaseDen: videoFPS,
			StartPts:    uint64(startPts / int64(sr/videoFPS)),
			SampleCount: uint32(durationSec * videoFPS),
			FrameLen:    64,
		})
	}
	totalSamples := int(durationSec * float64(sr))
	streams = append(streams, mpx.StreamDesc{
		Type: mpx.StreamAudio, Channels: uint8(channels), SampleRate: uint32(sr),
		TimebaseNum: 1, TimebaseDen: uint32(sr),
		StartPts: uint64(startPts), SampleCount: uint32(totalSamples),
		FrameLen: frameLen,
	})
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := mpx.NewWriter(f, streams)

	if withVideo {
		videoStart := startPts / int64(sr/videoFPS)
		nFrames := int(durationSec * videoFPS)
		for i := 0; i < nFrames; i++ {
			flags := uint8(0)
			if i%12 == 0 { // sparse keyframes
				flags |= mpx.FlagKeyframe
			}
			payload := make([]byte, 64)
			for j := range payload {
				payload[j] = byte(rng.Intn(256))
			}
			w.AddPacket(mpx.RawPacket{
				Stream: 0, Flags: flags, Pts: uint64(videoStart + int64(i)),
				Payload: payload,
			})
		}
	}

	audioStream := uint8(0)
	if withVideo {
		audioStream = 1
	}
	// Silence window in the middle to exercise the silence path.
	silStart, silEnd := totalSamples/3, totalSamples/3+sr/4
	for off := 0; off < totalSamples; off += frameLen {
		n := frameLen
		if off+n > totalSamples {
			n = totalSamples - off
		}
		planar := make([][]float64, channels)
		for c := range planar {
			planar[c] = make([]float64, n)
		}
		for i := 0; i < n; i++ {
			abs := off + i
			if abs >= silStart && abs < silEnd {
				continue
			}
			for c := 0; c < channels; c++ {
				freq := 220.0 * float64(c+1)
				planar[c][i] = toneAmplitude *
					math.Sin(2*math.Pi*freq*float64(abs)/float64(sr))
			}
		}
		w.AddPacket(mpx.RawPacket{
			Stream: audioStream, Pts: uint64(startPts + int64(off)),
			Payload: audio.EncodeInterleavedS16(planar),
		})
	}
	return w.Flush()
}

func writeVideoOnlySource(path string, seed int64, durationSec float64, startPts int64) error {
	rng := rand.New(rand.NewSource(seed))
	nFrames := int(durationSec * videoFPS)
	streams := []mpx.StreamDesc{{
		Type: mpx.StreamVideo, TimebaseNum: 1, TimebaseDen: videoFPS,
		StartPts: uint64(startPts), SampleCount: uint32(nFrames), FrameLen: 64,
	}}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := mpx.NewWriter(f, streams)
	for i := 0; i < nFrames; i++ {
		flags := uint8(0)
		if i%12 == 0 {
			flags |= mpx.FlagKeyframe
		}
		payload := make([]byte, 64)
		for j := range payload {
			payload[j] = byte(rng.Intn(256))
		}
		w.AddPacket(mpx.RawPacket{
			Stream: 0, Flags: flags, Pts: uint64(startPts + int64(i)),
			Payload: payload,
		})
	}
	return w.Flush()
}

func buildNormalManifest(dir string, seed int64, camA, camB, camC string) *manifest.Manifest {
	return &manifest.Manifest{
		ManifestID: "normal-seed-41",
		Seed:       seed,
		RootDir:    dir,
		Target:     manifest.Target{SampleRate: 48000, Channels: 2, LUFS: -16, TruePeakDB: -1},
		Sources: []manifest.Source{
			{
				ID: "camA", Path: camA, Timebase: [2]int64{1, 44100}, StartPts: 44100,
				Streams: []manifest.StreamBinding{
					{StreamID: "v0", MPXIndex: 0, Role: "video"},
					{StreamID: "a0", MPXIndex: 1, Role: "audio", Channels: 2, SampleRate: 44100},
				},
			},
			{
				ID: "camB", Path: camB, Timebase: [2]int64{1, 48000}, StartPts: 24000,
				Streams: []manifest.StreamBinding{
					{StreamID: "v0", MPXIndex: 0, Role: "video"},
					{StreamID: "a0", MPXIndex: 1, Role: "audio", Channels: 1, SampleRate: 48000},
				},
			},
			{
				ID: "camC", Path: camC, Timebase: [2]int64{1, 25}, StartPts: 12500,
				Streams: []manifest.StreamBinding{
					{StreamID: "v0", MPXIndex: 0, Role: "video"},
					{StreamID: "a0", MPXIndex: 1, Role: "audio", Optional: true},
				},
			},
		},
		Edits: []manifest.Edit{
			{ID: "e1", SourceID: "camA", StreamID: "a0", StartPts: 44100, Duration: 44100 * 2},
			{ID: "e2", SourceID: "camB", StreamID: "a0", StartPts: 24000, Duration: 48000},
			{ID: "e3", SourceID: "camC", StreamID: "a0", StartPts: 12500, Duration: 12500}, // missing audio -> silence
			{ID: "e4", SourceID: "", StartPts: 0, Duration: 48000},                         // empty edit -> silence
			{ID: "e5", SourceID: "camA", StreamID: "a0", StartPts: 44100 + 44100*3, Duration: 44100},
		},
	}
}

func buildDamagedManifest(dir string, seed int64, damaged string) *manifest.Manifest {
	return &manifest.Manifest{
		ManifestID: "damaged-seed-41",
		Seed:       seed,
		RootDir:    dir,
		Target:     manifest.Target{SampleRate: 48000, Channels: 2, LUFS: -16, TruePeakDB: -1},
		Sources: []manifest.Source{{
			ID: "src1", Path: damaged, Timebase: [2]int64{1, 48000}, StartPts: 48000,
			Streams: []manifest.StreamBinding{
				{StreamID: "v0", MPXIndex: 0, Role: "video"},
				{StreamID: "a0", MPXIndex: 1, Role: "audio", Channels: 2, SampleRate: 48000},
			},
		}},
		Edits: []manifest.Edit{{
			ID: "e1", SourceID: "src1", StreamID: "a0", StartPts: 48000, Duration: 48000 * 4,
		}},
	}
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
