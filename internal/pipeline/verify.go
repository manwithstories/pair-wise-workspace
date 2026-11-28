package pipeline

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"

	"archive/internal/index"
	"archive/internal/model"
	"archive/internal/store"
)

// VerifyMetrics aggregates every acceptance figure printed by verify.
type VerifyMetrics struct {
	RoundtripMatch float64
	RAPHit         float64
	RAPQueries     int
	SegmentMatch   int
	SegmentTotal   int
	SegmentHashes  []string
	ResumeEqual    int
	Quarantined    int
}

// rapQueryCount is the number of random-access probes per verify run.
const rapQueryCount = 600

// Verify re-checks a completed run: canonical record round-trip,
// random-access queries against brute force, segment hashes and a full
// clean rebuild for resume equivalence.
func Verify(cfg Config) (*VerifyMetrics, int, error) {
	cfg = cfg.withDefaults()
	if err := cfg.contained(); err != nil {
		return nil, ExitInputRejected, err
	}
	rep, err := LoadReport(cfg.ReportPath)
	if err != nil {
		return nil, ExitInputRejected, fmt.Errorf("no completed report: %w", err)
	}
	m := &VerifyMetrics{Quarantined: rep.Quarantined}

	// 1. Canonical record round-trip stability.
	m.RoundtripMatch = roundtripPercent(rep.Tracks)

	// 2. Segment hashes: recompute the deterministic chain in memory.
	dry := &Report{}
	if err := process(cfg, rep.Assets, dry, nil); err != nil {
		return nil, ExitOK, err
	}
	m.SegmentTotal = len(rep.Segments)
	for i, seg := range rep.Segments {
		m.SegmentHashes = append(m.SegmentHashes, seg.SHA256)
		if i < len(dry.Segments) && dry.Segments[i].SHA256 == seg.SHA256 &&
			dry.Segments[i].Quarantined == seg.Quarantined {
			m.SegmentMatch++
		}
	}

	// 3. Random-access queries vs brute force over the committed index.
	cs, err := store.NewChunkStore(cfg.IndexDir)
	if err != nil {
		return nil, ExitOK, err
	}
	q := index.NewQuerier(cs, len(rep.ChunkDigests))
	hits, total, err := rapCheck(q, rep, cfg.Seed)
	if err != nil {
		return nil, ExitOK, err
	}
	m.RAPQueries = total
	if total > 0 {
		m.RAPHit = 100 * float64(hits) / float64(total)
	}

	// 4. Resume equivalence: clean rebuild into a scratch dir must
	// produce identical chunk digests and segment hashes.
	eq, err := resumeEqual(cfg, rep)
	if err != nil {
		return nil, ExitOK, err
	}
	m.ResumeEqual = eq
	return m, ExitOK, nil
}

// roundtripPercent serialises and reparses every canonical track
// record, returning the percentage that is byte-identical afterwards.
func roundtripPercent(tracks []model.TrackRecord) float64 {
	if len(tracks) == 0 {
		return 100
	}
	ok := 0
	for _, tr := range tracks {
		raw, err := json.Marshal(tr)
		if err != nil {
			continue
		}
		var back model.TrackRecord
		if err := json.Unmarshal(raw, &back); err != nil {
			continue
		}
		raw2, err := json.Marshal(back)
		if err == nil && bytes.Equal(raw, raw2) {
			ok++
		}
	}
	return 100 * float64(ok) / float64(len(tracks))
}

// rapCheck runs rapQueryCount deterministic random-access queries and
// cross-checks each against a brute-force scan of all entries.
func rapCheck(q *index.Querier, rep *Report, seed int64) (hits, total int, err error) {
	videoStream := map[string]int{}
	for _, tr := range rep.Tracks {
		if tr.MediaType == model.MediaVideo {
			if _, ok := videoStream[tr.AssetID]; !ok {
				videoStream[tr.AssetID] = tr.StreamIndex
			}
		}
	}
	rng := rand.New(rand.NewSource(seed))
	for i := 0; i < rapQueryCount; i++ {
		asset := rep.Assets[rng.Intn(len(rep.Assets))]
		stream, ok := videoStream[asset]
		if !ok {
			continue
		}
		entries, err := q.Entries(asset)
		if err != nil {
			return 0, 0, err
		}
		var maxPTS int64
		have := false
		for _, e := range entries {
			if e.StreamIndex == stream && (!have || e.PTS > maxPTS) {
				maxPTS, have = e.PTS, true
			}
		}
		if !have {
			continue
		}
		target := rng.Int63n(maxPTS + 1)
		got, found, err := q.Query(asset, stream, target)
		if err != nil {
			return 0, 0, err
		}
		// Brute force: greatest PTS <= target among this stream's RAPs.
		var want index.Entry
		wantFound := false
		for _, e := range entries {
			if e.StreamIndex != stream || e.PTS > target {
				continue
			}
			if !wantFound || e.PTS > want.PTS {
				want, wantFound = e, true
			}
		}
		total++
		if found == wantFound && (!found || got.PacketIndex == want.PacketIndex) {
			hits++
		}
	}
	return hits, total, nil
}

// resumeEqual rebuilds the run from scratch and compares chunk digests
// and segment hashes. Returns 1 when identical.
func resumeEqual(cfg Config, rep *Report) (int, error) {
	scratch := filepath.Join(cfg.WorkDir, "verify_rebuild")
	defer os.RemoveAll(scratch)
	sub := Config{
		WorkDir:       scratch,
		AssetsDir:     cfg.AssetsDir,
		IndexDir:      filepath.Join(scratch, "index"),
		ReportPath:    filepath.Join(scratch, "report.json"),
		Seed:          cfg.Seed,
		ChunkSize:     cfg.ChunkSize,
		SegmentWindow: cfg.SegmentWindow,
	}
	rebuilt, code, err := Run(sub)
	if err != nil || code != ExitOK {
		return 0, fmt.Errorf("rebuild failed: code=%d err=%v", code, err)
	}
	if len(rebuilt.ChunkDigests) != len(rep.ChunkDigests) ||
		len(rebuilt.Segments) != len(rep.Segments) {
		return 0, nil
	}
	for i := range rep.ChunkDigests {
		if rep.ChunkDigests[i] != rebuilt.ChunkDigests[i] {
			return 0, nil
		}
	}
	for i := range rep.Segments {
		if rep.Segments[i].SHA256 != rebuilt.Segments[i].SHA256 {
			return 0, nil
		}
	}
	return 1, nil
}
