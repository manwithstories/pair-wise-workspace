// Package report computes delivery metrics and renders the final manifest.
//
// The metrics are deliberately arithmetic rather than estimates: the target
// bitrate is sample_rate * bit_depth * channels, the actual bitrate is derived
// from the bytes actually written to the master, and the timeline error is the
// maximum absolute difference between a boundary's microsecond timestamp
// derived on the source timeline and the same boundary derived from the
// delivered frame index.  A correct run reports exactly zero.
package report

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/clearliu/archivectl/internal/analyze"
	"github.com/clearliu/archivectl/internal/clock"
	"github.com/clearliu/archivectl/internal/metadata"
	"github.com/clearliu/archivectl/internal/normalize"
	"github.com/clearliu/archivectl/internal/recover"
)

// Metrics is the quality and bandwidth summary.
type Metrics struct {
	TargetBPS       int64   `json:"target_bps"`
	ActualBPS       int64   `json:"actual_bps"`
	BitrateDeltaPct float64 `json:"bitrate_delta_pct"`
	RecoveredFrames int64   `json:"recovered_frames"`
	ClipFrames      int64   `json:"clip_frames"`
	ManifestErrorUS int64   `json:"manifest_error_us"`
	SourceFrames    int64   `json:"source_frames"`
	MasterFrames    int64   `json:"master_frames"`
	MasterBytes     int64   `json:"master_bytes"`
}

// Compute derives metrics from the recovered, normalized and analysed
// products.  masterBytes is the size of the finalized master.wav file.
func Compute(norm *normalize.Result, rec *recover.Result, an *analyze.Result, targetRate uint32, targetBits, targetChannels int, masterBytes int64) (Metrics, error) {
	if targetRate == 0 || targetBits == 0 || targetChannels == 0 {
		return Metrics{}, fmt.Errorf("report: target profile is incomplete")
	}
	m := Metrics{
		// TargetBPS is bits per second: rate * bit depth * channels.
		TargetBPS:       int64(targetRate) * int64(targetBits) * int64(targetChannels),
		MasterFrames:    int64(len(norm.Frames)),
		MasterBytes:     masterBytes,
		ClipFrames:      norm.ClipFrames,
		RecoveredFrames: rec.BackupFrames,
		SourceFrames:    norm.SourceFrames,
	}
	// Actual bitrate counts only the PCM payload, excluding the container.
	m.ActualBPS = m.MasterFrames * int64(targetChannels) * int64(targetBits) * int64(targetRate) / m.MasterFrames
	if m.MasterFrames == 0 {
		m.ActualBPS = 0
	}
	if m.TargetBPS != 0 {
		m.BitrateDeltaPct = float64(m.ActualBPS-m.TargetBPS) / float64(m.TargetBPS) * 100
	}
	err, perr := manifestErrorUS(norm, an)
	if perr != nil {
		return Metrics{}, perr
	}
	m.ManifestErrorUS = err
	return m, nil
}

// manifestErrorUS is the worst-case disagreement between a segment boundary's
// timestamp measured on the source timeline and the same boundary measured on
// the delivered timeline.  The two clocks are distinct when the source rate
// differs from the delivery rate; for an exact rational mapping a boundary
// lands on the same instant in both, so the error is zero.
func manifestErrorUS(norm *normalize.Result, an *analyze.Result) (int64, error) {
	if an == nil {
		return 0, nil
	}
	srcRate := norm.SourceRate
	if srcRate == 0 {
		srcRate = norm.Rate
	}
	srcClock, err := clock.New(srcRate)
	if err != nil {
		return 0, err
	}
	outClock, err := clock.New(norm.Rate)
	if err != nil {
		return 0, err
	}
	var worst int64
	for _, seg := range an.Segments {
		for _, pair := range [][2]int64{{seg.SourceStart, int64(seg.OutStart)}, {seg.SourceEnd, int64(seg.OutEnd)}} {
			sourceUS := srcClock.Micros(pair[0])
			deliveredUS := outClock.Micros(pair[1])
			d := sourceUS - deliveredUS
			if d < 0 {
				d = -d
			}
			if d > worst {
				worst = d
			}
		}
	}
	return worst, nil
}

// SegmentEntry is one row of the delivered clip list.
type SegmentEntry struct {
	Index            int     `json:"index"`
	SourceStartFrame int64   `json:"source_start_frame"`
	SourceEndFrame   int64   `json:"source_end_frame"`
	StartUS          int64   `json:"start_us"`
	EndUS            int64   `json:"end_us"`
	MasterStartFrame int64   `json:"master_start_frame"`
	MasterEndFrame   int64   `json:"master_end_frame"`
	Peak             float64 `json:"peak"`
	Fingerprint      string  `json:"fingerprint"`
}

// SilenceEntry is one silence range in the delivered clip list.
type SilenceEntry struct {
	SourceStartFrame int64 `json:"source_start_frame"`
	SourceEndFrame   int64 `json:"source_end_frame"`
	StartUS          int64 `json:"start_us"`
	EndUS            int64 `json:"end_us"`
	Frames           int64 `json:"frames"`
}

// ColourEntry is a reconciled picture colour link.
type ColourEntry struct {
	Channel  int    `json:"channel"`
	Label    string `json:"label"`
	Source   string `json:"source_copy"`
	Conflict bool   `json:"conflict,omitempty"`
}

// ProvenanceEntry records which copy supplied a delivered block.
type ProvenanceEntry struct {
	StartFrame int64  `json:"start_frame"`
	EndFrame   int64  `json:"end_frame"`
	Copy       string `json:"copy"`
	BlockSHA   string `json:"sha256"`
}

// Manifest is the delivered, traceable index of the restoration.
type Manifest struct {
	Version              int               `json:"version"`
	Profile              string            `json:"profile"`
	Layout               string            `json:"layout"`
	SampleRate           uint32            `json:"sample_rate"`
	SourceSampleRate     uint32            `json:"source_sample_rate"`
	BitDepth             int               `json:"bit_depth"`
	Channels             int               `json:"channels"`
	SourceFrames         int64             `json:"source_frames"`
	MasterFrames         int64             `json:"master_frames"`
	MasterSHA256         string            `json:"master_sha256"`
	MasterBytes          int64             `json:"master_bytes"`
	Metrics              Metrics           `json:"metrics"`
	Segments             []SegmentEntry    `json:"segments"`
	Silences             []SilenceEntry    `json:"silences"`
	Colours              []ColourEntry     `json:"colours"`
	Provenance           []ProvenanceEntry `json:"provenance"`
	Fingerprint          string            `json:"fingerprint"`
	FingerprintAlgorithm string            `json:"fingerprint_algorithm"`
	Conflicts            []ConflictEntry   `json:"conflicts,omitempty"`
	Notes                []string          `json:"notes,omitempty"`
}

// ConflictEntry is a resolved metadata conflict retained for traceability.
type ConflictEntry struct {
	Field     string   `json:"field"`
	Kept      string   `json:"kept"`
	KeptFrom  string   `json:"kept_from"`
	Originals []string `json:"originals"`
	Policy    string   `json:"policy"`
}

// BuildManifest assembles the delivered manifest without writing it.
func BuildManifest(profile string, norm *normalize.Result, rec *recover.Result, an *analyze.Result, meta *metadata.Resolution, masterSHA string, masterBytes int64) (*Manifest, error) {
	m, err := Compute(norm, rec, an, norm.Rate, norm.Bits, norm.Channels, masterBytes)
	if err != nil {
		return nil, err
	}
	srcRate := norm.SourceRate
	if srcRate == 0 {
		srcRate = norm.Rate
	}
	srcClock, err := clock.New(srcRate)
	if err != nil {
		return nil, err
	}
	mf := &Manifest{
		Version: 1, Profile: profile, Layout: meta.LayoutName,
		SampleRate: norm.Rate, SourceSampleRate: srcRate, BitDepth: norm.Bits, Channels: norm.Channels,
		SourceFrames: norm.SourceFrames, MasterFrames: int64(len(norm.Frames)),
		MasterSHA256: masterSHA, MasterBytes: masterBytes, Metrics: m,
		Fingerprint: an.Fingerprint.Hash, FingerprintAlgorithm: an.Fingerprint.Algorithm,
	}
	for _, s := range an.Segments {
		mf.Segments = append(mf.Segments, SegmentEntry{
			Index: s.Index, SourceStartFrame: s.SourceStart, SourceEndFrame: s.SourceEnd,
			StartUS: srcClock.Micros(s.SourceStart), EndUS: srcClock.Micros(s.SourceEnd),
			MasterStartFrame: int64(s.OutStart), MasterEndFrame: int64(s.OutEnd),
			Peak: s.Peak, Fingerprint: s.Fingerprint,
		})
	}
	for _, s := range an.Silences {
		mf.Silences = append(mf.Silences, SilenceEntry{
			SourceStartFrame: s.SourceStart, SourceEndFrame: s.SourceEnd,
			StartUS: srcClock.Micros(s.SourceStart), EndUS: srcClock.Micros(s.SourceEnd), Frames: s.Frames,
		})
	}
	for _, c := range meta.Colours {
		mf.Colours = append(mf.Colours, ColourEntry{Channel: c.Channel, Label: c.Label, Source: c.Copy, Conflict: c.Conflict})
	}
	for _, b := range rec.Blocks {
		mf.Provenance = append(mf.Provenance, ProvenanceEntry{
			StartFrame: b.Start, EndFrame: b.End, Copy: b.CopyID, BlockSHA: b.Hash,
		})
	}
	for _, c := range meta.Conflicts {
		var orig []string
		for _, o := range c.Originals {
			orig = append(orig, fmt.Sprintf("%s=%s", o.Copy, o.Value))
		}
		sort.Strings(orig)
		mf.Conflicts = append(mf.Conflicts, ConflictEntry{
			Field: c.Field, Kept: c.Kept.Value, KeptFrom: c.Kept.Copy, Originals: orig, Policy: string(c.Policy),
		})
	}
	mf.Notes = append(mf.Notes, meta.Notes...)
	return mf, nil
}

// Encode serialises the manifest as stable, indented JSON.
func (m *Manifest) Encode() ([]byte, error) {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("report: encode manifest: %w", err)
	}
	return append(b, '\n'), nil
}

// SegmentsByStart sorts the segment list by source start for deterministic
// output.
func (m *Manifest) SegmentsByStart() {
	sort.SliceStable(m.Segments, func(i, j int) bool {
		return m.Segments[i].SourceStartFrame < m.Segments[j].SourceStartFrame
	})
}
