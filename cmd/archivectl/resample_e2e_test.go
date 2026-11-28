package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestRestoreResamples44100To48000 drives the whole pipeline from a 44.1 kHz
// source and asserts the delivered master is 48 kHz with an exact timeline.
func TestRestoreResamples44100To48000(t *testing.T) {
	dir := t.TempDir()
	write44100Set(t, dir)
	out := filepath.Join(t.TempDir(), "out")
	code, stdout, stderr := runCLI(t, "restore", "--input", dir, "--out", out, "--profile", "pcm48-24-4")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, stderr)
	}
	if !contains(stdout, "manifest_error_us=0") || !contains(stdout, "clip_frames=0") {
		t.Fatalf("timeline or clipping went wrong:\n%s", stdout)
	}
	b, err := os.ReadFile(filepath.Join(out, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m["sample_rate"].(float64) != 48000 || m["source_sample_rate"].(float64) != 44100 {
		t.Fatalf("rates wrong: sample_rate=%v source=%v", m["sample_rate"], m["source_sample_rate"])
	}
	// one second of 44.1 kHz becomes 48 000 delivered frames.
	if m["master_frames"].(float64) != 48000 {
		t.Fatalf("master_frames=%v want 48000", m["master_frames"])
	}
	if code, _, _ := runCLI(t, "verify", "--out", out); code != 0 {
		t.Fatalf("verify exit=%d", code)
	}
}

func contains(h, n string) bool {
	for i := 0; i+len(n) <= len(h); i++ {
		if h[i:i+len(n)] == n {
			return true
		}
	}
	return false
}

// write44100Set writes a one-second, 44.1 kHz, 4-channel set with matching
// block digests so restore has to resample it into the 48 kHz profile.
func write44100Set(t *testing.T, dir string) {
	t.Helper()
	const rate = 44100
	const ch = 4
	const bits = 24
	frames := 44100
	samples := make([]int32, frames*ch)
	for i := 0; i < frames; i++ {
		for c := 0; c < ch; c++ {
			v := int32(0)
			if i > 5000 && i < 40000 {
				v = int32(2000 * ((i*7 + c*101) % 50))
			}
			samples[i*ch+c] = v
		}
	}
	raw := encodeWAV(t, rate, bits, ch, samples)
	p := filepath.Join(dir, "primary.wav")
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	man := map[string]any{
		"version": 1,
		"project": "resample",
		"layout": map[string]any{"name": "quad", "channels": 4,
			"map": map[string]string{"0": "L", "1": "R", "2": "Ls", "3": "Rs"}},
		"target": map[string]any{"name": "pcm48-24-4", "sample_rate": 48000, "bit_depth": 24, "channels": 4, "layout": "quad"},
		"copies": []map[string]any{{
			"id": "primary", "path": "primary.wav", "role": "primary",
			"range":      map[string]any{"start": 0, "end": frames},
			"chunk_size": 5000,
			"channels":   ch, "sample_rate": rate,
			"chunks": blockDigests(t, samples, ch, bits, 5000, frames),
		}},
	}
	b, _ := json.MarshalIndent(man, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func blockDigests(t *testing.T, samples []int32, ch, bits int, chunk int64, frames int) []map[string]any {
	t.Helper()
	var out []map[string]any
	for start := int64(0); start < int64(frames); start += chunk {
		end := start + chunk
		if end > int64(frames) {
			end = int64(frames)
		}
		out = append(out, map[string]any{
			"start": start, "frames": end - start,
			"sha256": digestRange(samples, ch, bits, start, end),
		})
	}
	return out
}
