// Package pipeline orchestrates the probe, edit and audio stages behind the
// write-ahead journal. Every stage is journaled before its output is
// committed; a crash leaves the journal pointing at the first unfinished
// stage and resume replays only that stage onward.
package pipeline

import (
	"encoding/json"

	"mediad/internal/clock"
	"mediad/internal/edit"
	"mediad/internal/fault"
	"mediad/internal/manifest"
	"mediad/internal/probe"
)

// Options controls a run. CrashAfter names a stage that must fail with
// exit code 75 immediately after its begin record is journaled.
type Options struct {
	CrashAfter string
}

// Stats is the deterministic per-run summary printed by the CLI.
type Stats struct {
	ManifestID         string  `json:"manifest_id"`
	SampleRate         int64   `json:"sample_rate"`
	Channels           int     `json:"channels"`
	TotalSamples       int64   `json:"total_samples"`
	DurationMS         int64   `json:"duration_ms"`
	LUFS               float64 `json:"lufs"`
	TruePeakDBTP       float64 `json:"true_peak_dbtp"`
	SHA256             string  `json:"sha256"`
	OutputBytes        int64   `json:"output_bytes"`
	LocateErrorPackets int     `json:"locate_error_packets"`
	DamageOffsetBytes  int64   `json:"damage_offset_bytes"`
	DamageTimeMS       int64   `json:"damage_time_ms"`
	Damaged            bool    `json:"damaged"`
	SilenceSlots       int     `json:"silence_slots"`
	MissingAudioSlots  int     `json:"missing_audio_slots"`
	ResumeMS           int64   `json:"resume_ms"`
}

// probeBundle groups probe artifacts needed by later stages.
type probeBundle struct {
	reports map[string]*probe.Report
	infos   map[string]edit.SourceInfo
	stats   Stats
}

// probeSummary is the compact, journaled probe result. Full packet data is
// not persisted; on recovery the sources are re-scanned (a fast streaming
// pass), keeping the write-ahead log small and resume quick.
type probeSummary struct {
	Damaged            bool             `json:"damaged"`
	LocateErrorPackets int              `json:"locate_error_packets"`
	DamageOffsetBytes  int64            `json:"damage_offset_bytes"`
	DamageTimeMS       int64            `json:"damage_time_ms"`
	PerSource          map[string]bool  `json:"per_source_present"`
}

func (b *probeBundle) payload() (string, error) {
	sum := probeSummary{
		Damaged: b.stats.Damaged,
		LocateErrorPackets: b.stats.LocateErrorPackets,
		DamageOffsetBytes:  b.stats.DamageOffsetBytes,
		DamageTimeMS:       b.stats.DamageTimeMS,
		PerSource:          map[string]bool{},
	}
	for id, rep := range b.reports {
		sum.PerSource[id] = len(rep.Packets) > 0
	}
	d, err := json.Marshal(sum)
	return string(d), err
}

// runProbe scans every source and assembles edit planner inputs.
func runProbe(m *manifest.Manifest) (*probeBundle, error) {
	b := &probeBundle{
		reports: map[string]*probe.Report{},
		infos:   map[string]edit.SourceInfo{},
	}
	worstLocate := 0
	var firstDamage probe.DamageReport
	for i := range m.Sources {
		s := &m.Sources[i]
		abs := m.ResolvePath(s.Path)
		rep, err := probe.Scan(s, abs)
		if err != nil {
			return nil, err
		}
		b.reports[s.ID] = rep
		info := edit.SourceInfo{
			AbsPath: abs, Timebase: s.Timebase, StartPts: s.StartPts,
		}
		for _, bnd := range s.Streams {
			if bnd.Role != "audio" {
				continue
			}
			info.AudioMPXIndex = bnd.MPXIndex
			info.BindingOptional = bnd.Optional
			info.Channels = bnd.Channels
			info.SampleRate = bnd.SampleRate
		}
		info.HasAudio = !rep.MissingAudioBinding(audioBinding(s))
		b.infos[s.ID] = info
		if rep.LocateErrorPackets > worstLocate {
			worstLocate = rep.LocateErrorPackets
		}
		if len(rep.Damages) > 0 {
			b.stats.Damaged = true
			if firstDamage.OffsetBytes == 0 {
				firstDamage = rep.Damages[0]
			}
		}
	}
	b.stats.LocateErrorPackets = worstLocate
	b.stats.DamageOffsetBytes = firstDamage.OffsetBytes
	b.stats.DamageTimeMS = firstDamage.TimeMS
	return b, nil
}

func audioBinding(s *manifest.Source) manifest.StreamBinding {
	for _, b := range s.Streams {
		if b.Role == "audio" {
			return b
		}
	}
	return manifest.StreamBinding{Role: "audio", Optional: true}
}

// runEdit resolves the timeline plan.
func runEdit(m *manifest.Manifest, b *probeBundle) ([]edit.MappedEdit, error) {
	plan, err := edit.Plan(m, b.infos)
	if err != nil {
		return nil, err
	}
	// Guard the global timeline against overflow.
	total := edit.TotalOutputSamples(plan)
	if _, err := clock.Add(total, 0); err != nil {
		return nil, fault.New(fault.KindIllegalTimestamp, fault.PhaseEdit,
			"global timeline overflow")
	}
	return plan, nil
}
