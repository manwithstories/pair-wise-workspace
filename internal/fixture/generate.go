// Package fixture deterministically generates sample media metadata, its
// manifest, and damaged variants. All bytes are produced in code from a seed.
package fixture

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"

	"metaflow/internal/manifest"
)

// DefaultEvents is the acceptance total across all tracks.
const DefaultEvents = 12000

// Track quotas sum to DefaultEvents.
const (
	cueCount     = 3600
	chapterCount = 2400
	id3Count     = 2400
	emsgCount    = 1800
	seiCount     = 1800
)

// Options controls generation.
type Options struct {
	Seed     int64
	OutDir   string
	Damage   string // "", "sei-length", "vtt-truncate", "emsg-overflow"
	DamageAt int64  // byte offset for the damage
}

// Track IDs are stable across runs.
const (
	TrackCue     = 1
	TrackChapter = 2
	TrackID3     = 3
	TrackEmsg    = 4
	TrackSEI     = 5
)

// Generate writes every input, the manifest and a fixture report.
func Generate(opt Options) error {
	if err := os.MkdirAll(opt.OutDir, 0o755); err != nil {
		return err
	}
	rng := rand.New(rand.NewSource(opt.Seed))

	plan := []struct {
		id          int
		typ         manifest.InputType
		name        string
		count       int
		timescale   uint32
		anchorStart int64
		anchorEnd   int64
		progStart   int64
		progEnd     int64
	}{
		{TrackCue, manifest.TypeWebVTT, "cues.vtt", cueCount, 1000, 0, 3_600_000, 0, 3_596_000},
		{TrackChapter, manifest.TypeChapters, "chapters.jsonl", chapterCount, 1000, 0, 2_400_000, 0, 2_398_800},
		{TrackID3, manifest.TypeID3, "tags.id3", id3Count, 1000, 0, 2_400_000, 0, 2_402_400},
		{TrackEmsg, manifest.TypeEmsg, "events.mp4", emsgCount, 1000, 0, 1_800_000, 0, 1_799_100},
		{TrackSEI, manifest.TypeSEI, "annexb.h264", seiCount, 1000, 0, 1_800_000, 0, 1_798_200},
	}
	m := manifest.Manifest{Version: 1, ProgramTimescale: 1000}
	for _, p := range plan {
		t := manifest.Track{
			TrackID: p.id, Type: p.typ, Path: p.name, Timescale: p.timescale,
			Anchors: []manifest.Anchor{
				{SourceTick: p.anchorStart, ProgramTick: p.progStart},
				{SourceTick: p.anchorEnd / 2, ProgramTick: p.progStart + (p.progEnd-p.progStart)/2 + int64(rng.Intn(200))},
				{SourceTick: p.anchorEnd, ProgramTick: p.progEnd},
			},
		}
		m.Tracks = append(m.Tracks, t)
	}

	if opt.Damage == "anchor-regress" {
		a := m.Tracks[0].Anchors
		a[1].SourceTick, a[1].ProgramTick = a[0].SourceTick/2+1, a[0].ProgramTick
	}
	for _, t := range m.Tracks {
		path := filepath.Join(opt.OutDir, t.Path)
		if err := generateTrack(t, path, opt); err != nil {
			return err
		}
	}
	if err := writeManifest(filepath.Join(opt.OutDir, "manifest.json"), m); err != nil {
		return err
	}
	return writeReport(opt)
}

func generateTrack(t manifest.Track, path string, opt Options) error {
	switch t.TrackID {
	case TrackCue:
		return writeCues(path, opt, t)
	case TrackChapter:
		return writeChapters(path, opt, t)
	case TrackID3:
		return writeID3(path, opt, t)
	case TrackEmsg:
		return writeEmsg(path, opt, t)
	case TrackSEI:
		return writeSEI(path, opt, t)
	}
	return fmt.Errorf("unknown track %d", t.TrackID)
}

func writeManifest(path string, m manifest.Manifest) error {
	// Reuse the module's JSON shape: indented, stable field order.
	return os.WriteFile(path, encodeManifest(m), 0o644)
}

func writeReport(opt Options) error {
	var b []byte
	b = append(b, fmt.Sprintf("seed=%d\n", opt.Seed)...)
	b = append(b, fmt.Sprintf("events=%d\n", DefaultEvents)...)
	b = append(b, fmt.Sprintf("cue=%d chapter=%d id3=%d emsg=%d sei=%d\n",
		cueCount, chapterCount, id3Count, emsgCount, seiCount)...)
	if opt.Damage != "" {
		b = append(b, fmt.Sprintf("damage=%s at=%d\n", opt.Damage, opt.DamageAt)...)
	}
	return os.WriteFile(filepath.Join(opt.OutDir, "fixture.txt"), b, 0o644)
}

func encodeManifest(m manifest.Manifest) []byte {
	// A tiny fixed writer keeps key order deterministic regardless of map
	// iteration or struct tag changes.
	buf := make([]byte, 0, 1024)
	buf = append(buf, "{\n  \"version\": 1,\n  \"program_timescale\": "...)
	buf = appendInt(buf, int64(m.ProgramTimescale))
	buf = append(buf, ",\n  \"tracks\": [\n"...)
	for i, t := range m.Tracks {
		buf = append(buf, "    {\"track_id\": "...)
		buf = appendInt(buf, int64(t.TrackID))
		buf = append(buf, ", \"type\": \""...)
		buf = append(buf, string(t.Type)...)
		buf = append(buf, "\", \"path\": \""...)
		buf = append(buf, t.Path...)
		buf = append(buf, "\", \"timescale\": "...)
		buf = appendInt(buf, int64(t.Timescale))
		buf = append(buf, ", \"anchors\": ["...)
		for j, a := range t.Anchors {
			if j > 0 {
				buf = append(buf, ", "...)
			}
			buf = append(buf, "{\"source_tick\": "...)
			buf = appendInt(buf, a.SourceTick)
			buf = append(buf, ", \"program_tick\": "...)
			buf = appendInt(buf, a.ProgramTick)
			buf = append(buf, '}')
		}
		buf = append(buf, "]}"...)
		if i < len(m.Tracks)-1 {
			buf = append(buf, ',')
		}
		buf = append(buf, '\n')
	}
	buf = append(buf, "  ]\n}\n"...)
	return buf
}

func appendInt(b []byte, v int64) []byte {
	var tmp [20]byte
	i := len(tmp)
	neg := v < 0
	if neg {
		v = -v
	}
	if v == 0 {
		i--
		tmp[i] = '0'
	}
	for v > 0 {
		i--
		tmp[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		tmp[i] = '-'
	}
	return append(b, tmp[i:]...)
}
