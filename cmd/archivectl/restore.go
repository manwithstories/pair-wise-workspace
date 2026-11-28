package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/clearliu/archivectl/internal/analyze"
	"github.com/clearliu/archivectl/internal/catalog"
	"github.com/clearliu/archivectl/internal/commit"
	"github.com/clearliu/archivectl/internal/fault"
	"github.com/clearliu/archivectl/internal/journal"
	"github.com/clearliu/archivectl/internal/metadata"
	"github.com/clearliu/archivectl/internal/normalize"
	"github.com/clearliu/archivectl/internal/recover"
	"github.com/clearliu/archivectl/internal/report"
	"github.com/clearliu/archivectl/internal/riff"
)

// JournalName is the WAL file kept inside the output directory.
const JournalName = "journal.jsonl"

// StopAfterPrepared is the --stop-after value that simulates an interruption.
const StopAfterPrepared = "prepared"

type restoreOptions struct {
	Input     string
	Out       string
	Profile   profileSpec
	Policy    metadata.Policy
	ChunkSize int64
	StopAfter string
	Stdout    io.Writer
}

// runRestore executes the full pipeline into a staged deliverable and either
// publishes it atomically or stops with a simulated interruption after the
// staging receipt is written.
//
// Journal lifecycle: each producing stage is appended as "prepared" before its
// artifact exists and as "committed" once its hash is known, so an interrupted
// run leaves a record naming exactly what it was about to write.  The WAL and
// the staging receipt are both inside the staging directory and are published
// together, which is why replay against a clean output is simply a copy.
func runRestore(opts restoreOptions) error {
	manifestPath, err := resolveManifest(opts.Input)
	if err != nil {
		return err
	}
	m, err := catalog.Load(manifestPath)
	if err != nil {
		return err
	}
	overrideTarget(m, opts.Profile)
	if opts.Policy != "" && !opts.Policy.Valid() {
		return fault.Formatf("cli", "unknown policy %q", opts.Policy)
	}

	stage, err := commit.NewStage(opts.Out)
	if err != nil {
		return err
	}
	wal, err := journal.Open(filepath.Join(stage.Dir(), JournalName))
	if err != nil {
		stage.Abort()
		return err
	}
	defer wal.Close()

	fail := func(err error) error {
		_ = wal.Close()
		stage.Abort()
		return err
	}

	// --- scan
	scanHashes, facts, ixml, err := scanCopies(m, opts.Stdout)
	if err != nil {
		return fail(err)
	}
	if _, err := wal.Append(journal.Record{
		Stage: "scan", State: "committed",
		Inputs: inputsFromMap(scanHashes),
		Range:  journal.Range{Start: 0, End: sourceFrames(m)},
		Note:   fmt.Sprintf("%d copies scanned", len(m.Copies)),
	}); err != nil {
		return fail(err)
	}

	// --- recover: prepared before, committed after.
	recRange := journal.Range{Start: 0, End: sourceFrames(m)}
	recPrep, err := wal.Append(journal.Record{
		Stage: "recover", State: "prepared",
		Inputs: inputsFromMap(scanHashes), Range: recRange,
		Note: "assembling canonical PCM from verified blocks",
	})
	if err != nil {
		return fail(err)
	}
	rec, err := recover.Restore(m, recover.Options{ChunkSize: opts.ChunkSize})
	if err != nil {
		return fail(err)
	}
	if _, err := wal.Append(journal.Record{
		Stage: "recover", State: "committed",
		Inputs: inputsFromMap(scanHashes), Range: recRange,
		Artifacts: []journal.Artifact{{Path: "canonical", SHA: blockDigest(rec), Bytes: rec.Frames * int64(rec.Channels*rec.Bits/8)}},
		Note:      fmt.Sprintf("recovered_frames=%d blocks=%d", rec.BackupFrames, len(rec.Blocks)),
	}); err != nil {
		return fail(err)
	}
	_ = recPrep

	// --- metadata
	metaRes, err := metadata.Reconcile(metadata.Input{Manifest: m, Policy: opts.Policy, IXML: ixml, Observed: facts})
	if err != nil {
		return fail(err)
	}

	// --- normalize + master: prepared before, committed after.
	normPrep, err := wal.Append(journal.Record{
		Stage: "normalize", State: "prepared",
		Inputs: []journal.Input{{Name: "recover", SHA: blockDigest(rec)}},
		Range:  recRange,
		Note:   fmt.Sprintf("target=%dHz/%dbit/%dch", opts.Profile.Rate, opts.Profile.Bits, opts.Profile.Channels),
	})
	if err != nil {
		return fail(err)
	}
	norm, err := normalize.Normalize(rec.Samples, normalize.Config{
		SourceRate: rec.Rate, SourceBits: rec.Bits, SourceChan: rec.Channels,
		TargetRate: opts.Profile.Rate, TargetBits: opts.Profile.Bits, TargetChan: opts.Profile.Channels,
		ChannelMap: metaRes.ChannelMap,
	})
	if err != nil {
		return fail(err)
	}
	masterName := "master.wav"
	masterHash, masterBytes, err := writeMaster(filepath.Join(stage.Dir(), masterName), norm)
	if err != nil {
		return fail(err)
	}
	if err := stage.Adopt(masterName); err != nil {
		return fail(err)
	}
	if _, err := wal.Append(journal.Record{
		Stage: "normalize", State: "committed",
		Inputs:    []journal.Input{{Name: "recover", SHA: blockDigest(rec)}},
		Range:     recRange,
		Artifacts: []journal.Artifact{{Path: masterName, SHA: masterHash, Bytes: masterBytes}},
		Note:      fmt.Sprintf("clip_frames=%d", norm.ClipFrames),
	}); err != nil {
		return fail(err)
	}
	_ = normPrep

	// --- analyze
	an, err := analyze.Analyze(norm, analyze.DefaultConfig(norm.Rate))
	if err != nil {
		return fail(err)
	}
	if _, err := wal.Append(journal.Record{
		Stage: "analyze", State: "committed",
		Inputs: []journal.Input{{Name: "master", SHA: masterHash}},
		Range:  recRange,
		Note:   fmt.Sprintf("segments=%d silences=%d", len(an.Segments), len(an.Silences)),
	}); err != nil {
		return fail(err)
	}

	// --- report: the manifest is the final artifact.
	mf, err := report.BuildManifest(opts.Profile.Name, norm, rec, an, metaRes, masterHash, masterBytes)
	if err != nil {
		return fail(err)
	}
	mf.Notes = append(mf.Notes, rec.Notes...)
	manifestBytes, err := mf.Encode()
	if err != nil {
		return fail(err)
	}
	if err := stage.WriteBytes("manifest.json", manifestBytes); err != nil {
		return fail(err)
	}
	manifestSHA := hashString(string(manifestBytes))
	if _, err := wal.Append(journal.Record{
		Stage: "report", State: "committed",
		Inputs:    []journal.Input{{Name: "master", SHA: masterHash}},
		Range:     recRange,
		Artifacts: []journal.Artifact{{Path: "manifest.json", SHA: manifestSHA, Bytes: int64(len(manifestBytes))}},
		Note:      fmt.Sprintf("target_bps=%d segments=%d", mf.Metrics.TargetBPS, len(mf.Segments)),
	}); err != nil {
		return fail(err)
	}
	if err := wal.Close(); err != nil {
		return fail(err)
	}
	// The journal is itself an artifact of the run.
	if err := stage.Adopt(JournalName); err != nil {
		return fail(err)
	}

	summary := renderSummary(mf, rec, an, wal, opts.Profile)
	if opts.StopAfter == StopAfterPrepared {
		if err := stage.WriteReceipt(); err != nil {
			return fail(err)
		}
		fmt.Fprint(opts.Stdout, summary)
		fmt.Fprintf(opts.Stdout, "\nSIMULATED INTERRUPTION: deliverable fully prepared and receipted but not published\n")
		fmt.Fprintf(opts.Stdout, "staged deliverable kept at %s\n", stage.Dir())
		fmt.Fprintf(opts.Stdout, "run: archivectl resume --out %s\n", cleanOut(opts.Out))
		return fault.Interrupt("commit", "stopped after prepared stage %q", "report")
	}
	if opts.StopAfter != "" && opts.StopAfter != StopAfterPrepared {
		return fail(fault.Formatf("cli", "unknown --stop-after value %q (want prepared)", opts.StopAfter))
	}
	if err := stage.Publish(); err != nil {
		return err
	}
	fmt.Fprint(opts.Stdout, summary)
	return nil
}

// renderSummary formats the terminal success report with every field the
// acceptance checklist requires.
func renderSummary(mf *report.Manifest, rec *recover.Result, an *analyze.Result, wal *journal.Log, p profileSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "restored %s  profile=%s  layout=%s\n", mf.Profile, mf.Profile, mf.Layout)
	fmt.Fprintf(&b, "  sample_rate=%d bit_depth=%d channels=%d\n", mf.SampleRate, mf.BitDepth, mf.Channels)
	fmt.Fprintf(&b, "  source_frames=%d master_frames=%d recovered_frames=%d\n", mf.SourceFrames, mf.MasterFrames, mf.Metrics.RecoveredFrames)
	fmt.Fprintf(&b, "  segments=%d silences=%d colours=%d conflicts=%d\n", len(mf.Segments), len(mf.Silences), len(mf.Colours), len(mf.Conflicts))
	fmt.Fprintf(&b, "  target_bps=%d actual_bps=%d bitrate_delta_pct=%.2f\n", mf.Metrics.TargetBPS, mf.Metrics.ActualBPS, mf.Metrics.BitrateDeltaPct)
	fmt.Fprintf(&b, "  clip_frames=%d recovered_frames=%d manifest_error_us=%d\n", mf.Metrics.ClipFrames, mf.Metrics.RecoveredFrames, mf.Metrics.ManifestErrorUS)
	fmt.Fprintf(&b, "  master_sha256=%s\n", mf.MasterSHA256)
	fmt.Fprintf(&b, "  fingerprint=%s (%s)\n", mf.Fingerprint, mf.FingerprintAlgorithm)
	if len(rec.Issues) > 0 {
		fmt.Fprintf(&b, "  copy_issues=%d\n", len(rec.Issues))
		for i, iss := range rec.Issues {
			if i >= 3 {
				break
			}
			fmt.Fprintf(&b, "    - %s [%d,%d): %s\n", iss.Copy, iss.Start, iss.End, iss.Reason)
		}
	}
	for _, n := range mf.Notes {
		fmt.Fprintf(&b, "  note: %s\n", n)
	}
	if wal != nil {
		fmt.Fprintf(&b, "  journal: %s\n", wal.Summary())
	}
	return b.String()
}

func overrideTarget(m *catalog.Manifest, p profileSpec) {
	m.Target = catalog.Target{Name: p.Name, SampleRate: p.Rate, BitDepth: p.Bits, Channels: p.Channels, Layout: p.Layout}
}

func sourceFrames(m *catalog.Manifest) int64 {
	var n int64
	for _, c := range m.Copies {
		if c.Range.End > n {
			n = c.Range.End
		}
	}
	return n
}

func inputsFromMap(hashes map[string]string) []journal.Input {
	var out []journal.Input
	for _, c := range sortedKeys(hashes) {
		out = append(out, journal.Input{Name: c, SHA: hashes[c]})
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sortStrings(keys)
	return keys
}

func sortStrings(s []string) {
	for i := 0; i < len(s); i++ {
		for j := i + 1; j < len(s); j++ {
			if s[j] < s[i] {
				s[i], s[j] = s[j], s[i]
			}
		}
	}
}

func blockDigest(rec *recover.Result) string {
	h := strings.Builder{}
	for _, b := range rec.Blocks {
		h.WriteString(b.Hash)
	}
	return hashString(h.String())
}

func hashString(s string) string {
	sum := sha256String(s)
	return sum
}

// scanCopies performs a strict scan of every copy.  A structurally invalid or
// truncated container is not fatal at this stage: truncation is recoverable
// from backups, and a malformed container disables only that copy.  The scan
// facts feed metadata reconciliation.
func scanCopies(m *catalog.Manifest, stdout io.Writer) (map[string]string, map[string]metadata.Facts, map[string][]byte, error) {
	hashes := map[string]string{}
	facts := map[string]metadata.Facts{}
	ixml := map[string][]byte{}
	for _, c := range m.Copies {
		sum, _, err := journal.HashFile(c.Path)
		if err != nil {
			return nil, nil, nil, err
		}
		hashes[c.ID] = sum
		info, serr := riff.ScanFile(c.Path)
		if serr != nil {
			if fault.CodeOf(serr) != "truncated" {
				return nil, nil, nil, serr
			}
			info, serr = riff.ScanFileLenient(c.Path)
			if serr != nil {
				return nil, nil, nil, serr
			}
			fmt.Fprintf(stdout, "  copy %s: truncated container (recovery will rely on per-block digests)\n", c.ID)
		}
		facts[c.ID] = metadata.Facts{Channels: int(info.Format.Channels), SampleRate: info.Format.SampleRate, Bits: int(info.Format.BitsPerSamp)}
		if len(info.IXML) > 0 {
			ixml[c.ID] = info.IXML
		}
	}
	return hashes, facts, ixml, nil
}

// writeMaster streams the normalized render into a WAV container and returns
// its SHA-256 and byte size.
func writeMaster(path string, norm *normalize.Result) (string, int64, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return "", 0, fault.New(fault.KindUnknown, "master", fmt.Sprintf("create %s: %v", path, err))
	}
	defer f.Close()
	if err := writeWAV(f, norm); err != nil {
		return "", 0, err
	}
	sum, n, err := journal.HashFile(path)
	if err != nil {
		return "", 0, err
	}
	return sum, n, nil
}

// readJSONManifest loads a delivered manifest for verify.
func readJSONManifest(path string) (*report.Manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fault.Formatf("verify", "read manifest %s: %v", path, err)
	}
	var m report.Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fault.Formatf("verify", "parse manifest %s: %v", path, err)
	}
	return &m, nil
}
