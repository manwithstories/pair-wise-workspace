package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"mediad/internal/audio"
	"mediad/internal/clock"
	"mediad/internal/edit"
	"mediad/internal/fault"
	"mediad/internal/manifest"
	"mediad/internal/txn"
)

// Exit codes mandated by the delivery contract.
const (
	ExitOK            = 0
	ExitGeneric       = 1
	ExitDamaged       = 2
	ExitCrashInjected = 75
)

const outputName = "output.wav"

// Run executes the full pipeline with write-ahead journaling. On recovery
// the committed stages are replayed from the journal and skipped.
func Run(manifestPath, outDir string, opts Options) (*Stats, int, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, ExitGeneric, err
	}
	j, err := txn.OpenJournal(outDir)
	if err != nil {
		_ = txn.Rollback(outDir)
		return nil, ExitGeneric, err
	}
	defer j.Close()

	m, err := manifest.Load(manifestPath)
	if err != nil {
		return nil, ExitGeneric, err
	}

	// Roll back any staged leftovers before redoing unfinished work.
	if err := txn.Rollback(outDir); err != nil {
		return nil, ExitGeneric, err
	}

	// A pre-existing, non-empty journal means this is a recovery run. Time
	// only the in-process recovery work (excluding process startup and the
	// manifest load) so resume_ms reflects the actual redo cost.
	recovery := j.HasHistory()
	resumeStart := time.Now()

	// Stage 1: probe.
	bundle, code, err := stageProbe(j, m, opts)
	if err != nil {
		return nil, code, err
	}

	// Stage 2: edit planning.
	plan, code, err := stageEdit(j, m, bundle, opts)
	if err != nil {
		return nil, code, err
	}

	// Stage 3: audio render, normalize and convert.
	stats, code, err := stageAudio(j, m, bundle, plan, outDir, opts)
	if err != nil {
		return nil, code, err
	}

	// Stage 4: final atomic publish and verification.
	stats, code, err = stageFinal(j, bundle, outDir, stats)
	if err != nil {
		return nil, code, err
	}
	stats.ManifestID = m.ManifestID
	if recovery {
		stats.ResumeMS = time.Since(resumeStart).Milliseconds()
	}
	if err := WriteStats(outDir, stats); err != nil {
		return nil, ExitGeneric, err
	}
	return stats, exitForDamage(bundle), nil
}

const statsName = "stats.json"

// WriteStats atomically persists the run summary for later verification.
func WriteStats(outDir string, stats *Stats) error {
	b, err := json.MarshalIndent(stats, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(outDir, "."+statsName+".tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(outDir, statsName))
}

// ReadStats loads a persisted run summary.
func ReadStats(outDir string) (*Stats, error) {
	b, err := os.ReadFile(filepath.Join(outDir, statsName))
	if err != nil {
		return nil, err
	}
	var st Stats
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func stageProbe(j *txn.Journal, m *manifest.Manifest, opts Options) (*probeBundle, int, error) {
	if j.IsCommitted(txn.StageProbe) {
		// Reconstruct from the committed payload.
		return restoreProbe(j, m)
	}
	if err := j.Begin(txn.StageProbe, m.ManifestID); err != nil {
		return nil, ExitGeneric, err
	}
	if opts.CrashAfter == txn.StageProbe {
		return nil, ExitCrashInjected, crashError(txn.StageProbe)
	}
	bundle, err := runProbe(m)
	if err != nil {
		return nil, ExitGeneric, err
	}
	payload, err := bundle.payload()
	if err != nil {
		return nil, ExitGeneric, err
	}
	if err := j.Commit(txn.StageProbe, "", 0, 0, sha256Text(payload), payload); err != nil {
		return nil, ExitGeneric, err
	}
	return bundle, ExitOK, nil
}

func stageEdit(j *txn.Journal, m *manifest.Manifest, b *probeBundle,
	opts Options) ([]edit.MappedEdit, int, error) {
	if j.IsCommitted(txn.StageEdit) {
		return restorePlan(j, m, b)
	}
	if err := j.Begin(txn.StageEdit, ""); err != nil {
		return nil, ExitGeneric, err
	}
	if opts.CrashAfter == txn.StageEdit {
		return nil, ExitCrashInjected, crashError(txn.StageEdit)
	}
	plan, err := runEdit(m, b)
	if err != nil {
		return nil, ExitGeneric, err
	}
	payload, _ := json.Marshal(plan)
	if err := j.Commit(txn.StageEdit, "", 0, edit.TotalOutputSamples(plan),
		sha256Text(string(payload)), string(payload)); err != nil {
		return nil, ExitGeneric, err
	}
	return plan, ExitOK, nil
}

func stageAudio(j *txn.Journal, m *manifest.Manifest, b *probeBundle,
	plan []edit.MappedEdit, outDir string, opts Options) (*Stats, int, error) {
	if j.IsCommitted(txn.StageAudio) {
		return restoreAudio(j)
	}
	if err := j.Begin(txn.StageAudio, ""); err != nil {
		return nil, ExitGeneric, err
	}
	if opts.CrashAfter == txn.StageAudio {
		return nil, ExitCrashInjected, crashError(txn.StageAudio)
	}
	rendered := renderAudio(plan, b.reports)
	loud := rendered.applyGain(m.Target.LUFS, m.Target.TruePeakDB)

	bridge, err := audio.NewFFmpegBridge()
	if err != nil {
		return nil, ExitGeneric, fault.New(fault.KindUnrecoverable, fault.PhaseAudio,
			"FFmpeg filter graph: "+err.Error())
	}
	defer bridge.Free()
	// Stage into a hidden tmp file; the final stage atomically renames it.
	// Conversion streams chunk-by-chunk straight to disk so no whole-file
	// PCM buffer is resident.
	tmpPath := filepath.Join(outDir, "."+outputName+".tmp")
	wav, err := audio.NewWAVWriter(tmpPath, int(clock.MasterRate), 2)
	if err != nil {
		return nil, ExitGeneric, err
	}
	if _, err := bridge.Convert32To(wav, rendered.buf.left, rendered.buf.right); err != nil {
		wav.Close()
		return nil, ExitGeneric, fault.New(fault.KindUnrecoverable, fault.PhaseAudio,
			"FFmpeg conversion: "+err.Error())
	}
	if err := wav.Close(); err != nil {
		return nil, ExitGeneric, err
	}
	hash, size, err := hashFile(tmpPath)
	if err != nil {
		return nil, ExitGeneric, err
	}
	stats := &Stats{
		SampleRate: clock.MasterRate, Channels: 2,
		TotalSamples: int64(len(rendered.buf.left)),
		DurationMS:   int64(len(rendered.buf.left)) * 1000 / clock.MasterRate,
		LUFS:         loud.IntegratedLUFS, TruePeakDBTP: loud.TruePeakDBTP,
		OutputBytes: size, SHA256: hash,
		SilenceSlots: rendered.silenceSlots, MissingAudioSlots: rendered.missingSlots,
		LocateErrorPackets: b.stats.LocateErrorPackets,
		DamageOffsetBytes:  b.stats.DamageOffsetBytes,
		DamageTimeMS:       b.stats.DamageTimeMS, Damaged: b.stats.Damaged,
	}
	payload, _ := json.Marshal(stats)
	if err := j.Commit(txn.StageAudio, outputName, size, stats.TotalSamples,
		hash, string(payload)); err != nil {
		return nil, ExitGeneric, err
	}
	return stats, ExitOK, nil
}

func stageFinal(j *txn.Journal, b *probeBundle, outDir string,
	stats *Stats) (*Stats, int, error) {
	if j.IsCommitted(txn.StageFinal) {
		return stats, ExitOK, nil
	}
	if err := j.Begin(txn.StageFinal, ""); err != nil {
		return nil, ExitGeneric, err
	}
	tmp := filepath.Join(outDir, "."+outputName+".tmp")
	final := filepath.Join(outDir, outputName)
	if err := txn.VerifyOutput(tmp, stats.SHA256, stats.OutputBytes); err != nil {
		_ = txn.Rollback(outDir)
		return nil, ExitGeneric, err
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = txn.Rollback(outDir)
		return nil, ExitGeneric, err
	}
	if err := j.Commit(txn.StageFinal, final, stats.OutputBytes,
		stats.TotalSamples, stats.SHA256, ""); err != nil {
		_ = txn.Rollback(outDir)
		return nil, ExitGeneric, err
	}
	// Re-verify the published file to prove no overwrite corruption.
	if err := txn.VerifyOutput(final, stats.SHA256, stats.OutputBytes); err != nil {
		return nil, ExitGeneric, err
	}
	return stats, ExitOK, nil
}

func exitForDamage(b *probeBundle) int {
	if b.stats.Damaged {
		return ExitDamaged
	}
	return ExitOK
}

func crashError(stage string) error {
	return fault.New(fault.KindUnrecoverable, fault.Phase(stage),
		"crash injected after "+stage+" begin")
}

func sha256Text(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := copyAll(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, err
}
