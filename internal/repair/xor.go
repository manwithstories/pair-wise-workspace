// Package repair restores missing or corrupt blocks per rendition window
// using XOR parity and records resumable progress in a journal.
package repair

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"archivist/internal/demux"
	"archivist/internal/model"
)

// WindowStatus is the terminal state of one recovery group.
type WindowStatus string

const (
	StatusVerified      WindowStatus = "verified"
	StatusRecovered     WindowStatus = "recovered"
	StatusUnrecoverable WindowStatus = "unrecoverable"
)

// WindowResult summarizes one track/rendition/window recovery group.
type WindowResult struct {
	Key         string       `json:"key"`
	TrackID     string       `json:"track_id"`
	Rendition   string       `json:"rendition"`
	Window      int64        `json:"window"`
	Status      WindowStatus `json:"status"`
	Missing     []string     `json:"missing_coords"`
	Recovered   []string     `json:"recovered_coords"`
	Reason      string       `json:"reason,omitempty"`
	InputDigest string       `json:"input_digest"`
}

// Report aggregates every group for metrics and evidence.
type Report struct {
	Windows             []*WindowResult `json:"windows"`
	RecoverableMissing  int             `json:"recoverable_missing"`
	RecoveredMissing    int             `json:"recovered_missing"`
	UnrecoverableGroups int             `json:"unrecoverable_groups"`
}

// GroupKey identifies a recovery group deterministically.
func GroupKey(trackID, rendition string, window int64) string {
	return fmt.Sprintf("%s|%s|%d", trackID, rendition, window)
}

func sha256Hex(p []byte) string {
	s := sha256.Sum256(p)
	return hex.EncodeToString(s[:])
}

// member is one expected block inside a window.
type member struct {
	coord       string
	seq         int64
	pts         model.Rat
	duration    model.Rat
	sampleStart int64
	sampleCount int64
	record      *demux.Record // nil when absent from the archive
	wantHash    string
	wantSize    int64
}

type group struct {
	trackID   string
	rendition string
	window    int64
	members   []*member
	parity    *demux.Record
}

// RepairBundle runs recovery over every window group in the bundle, skipping
// groups the journal already certified for the identical input digest.
func RepairBundle(b *demux.Bundle, j *Journal) (*Report, error) {
	groups, err := collectGroups(b)
	if err != nil {
		return nil, err
	}
	rep := &Report{}
	for _, g := range groups {
		digest := groupDigest(g)
		key := GroupKey(g.trackID, g.rendition, g.window)
		if st, ok := j.Lookup(key, digest); ok {
			rep.Windows = append(rep.Windows, st)
			tally(rep, st)
			// A resumed recovered window re-runs reconstruction so the fresh
			// bundle contains the recovered payloads.
			if st.Status == StatusRecovered {
				if r2 := repairGroup(g, digest); r2.Status != StatusRecovered {
					return nil, model.Wrap(model.CodeJournalCorrupt,
						"journal certified window no longer recoverable", nil)
				} else {
					for _, m := range g.members {
						if m.record != nil && !containsRecord(b.Records, m.record) {
							b.Records = append(b.Records, m.record)
						}
					}
				}
			}
			continue
		}
		res := repairGroup(g, digest)
		rep.Windows = append(rep.Windows, res)
		tally(rep, res)
		// Re-attach blocks reconstructed from absent members so downstream
		// fan-in and remux stages see the recovered payloads.
		if res.Status == StatusRecovered {
			for _, m := range g.members {
				if m.record != nil && !containsRecord(b.Records, m.record) {
					b.Records = append(b.Records, m.record)
				}
			}
		}
		if err := j.Record(*res); err != nil {
			return nil, err
		}
	}
	return rep, nil
}

func tally(rep *Report, w *WindowResult) {
	missing := len(w.Missing)
	if w.Status == StatusUnrecoverable {
		rep.UnrecoverableGroups++
		rep.RecoverableMissing += 0 // over-capacity losses are not "recoverable"
		return
	}
	rep.RecoverableMissing += missing
	rep.RecoveredMissing += len(w.Recovered)
}

// repairGroup verifies hashes and recovers at most one missing block.
func repairGroup(g *group, digest string) *WindowResult {
	res := &WindowResult{
		Key:     GroupKey(g.trackID, g.rendition, g.window),
		TrackID: g.trackID, Rendition: g.rendition, Window: g.window,
		Status: StatusVerified, InputDigest: digest,
	}
	var good [][]byte
	var bad []*member
	for _, m := range g.members {
		switch {
		case m.record == nil:
			bad = append(bad, m)
		case m.wantHash != "" && sha256Hex(m.record.Payload) != m.wantHash:
			bad = append(bad, m)
		default:
			good = append(good, m.record.Payload)
		}
	}
	for _, m := range bad {
		res.Missing = append(res.Missing, m.coord)
	}
	if len(bad) == 0 {
		return res
	}
	if len(bad) > 1 {
		res.Status = StatusUnrecoverable
		res.Reason = fmt.Sprintf("%d blocks lost, XOR parity restores only one", len(bad))
		return res
	}
	if g.parity == nil {
		res.Status = StatusUnrecoverable
		res.Reason = "parity block absent"
		return res
	}
	if g.parity.Hash != "" && sha256Hex(g.parity.Payload) != g.parity.Hash {
		res.Status = StatusUnrecoverable
		res.Reason = "parity block checksum mismatch"
		return res
	}
	m := bad[0]
	rebuilt, err := xorReconstruct(good, g.parity.Payload, m.wantSize)
	if err != nil {
		res.Status = StatusUnrecoverable
		res.Reason = err.Error()
		return res
	}
	if m.wantHash != "" && sha256Hex(rebuilt) != m.wantHash {
		res.Status = StatusUnrecoverable
		res.Reason = "reconstructed block failed checksum verification"
		return res
	}
	if m.record == nil {
		kind := demux.KindFrame
		path := m.coord
		if g.rendition == "" {
			kind = demux.KindAudio
			path = fmt.Sprintf("audio/%s/%d.bin", g.trackID, m.seq)
		} else {
			path = fmt.Sprintf("frame/%s/%s/%d.png", g.trackID, g.rendition, m.seq)
		}
		m.record = &demux.Record{
			Kind: kind, TrackID: g.trackID, Rendition: g.rendition,
			Seq: m.seq, Window: g.window,
			PTS: m.pts, Duration: m.duration,
			SampleStart: m.sampleStart, SampleCount: m.sampleCount,
			Hash: m.wantHash, Size: m.wantSize, Payload: rebuilt,
			Path: path,
		}
	} else {
		m.record.Payload = rebuilt
	}
	res.Status = StatusRecovered
	res.Recovered = []string{m.coord}
	return res
}

// xorReconstruct XORs all good blocks with parity over the common fixed width.
// Every block (including the parity) is zero-padded to the window width, so a
// shorter missing block is recovered exactly and truncated to its real size.
func xorReconstruct(good [][]byte, parity []byte, wantSize int64) ([]byte, error) {
	width := len(parity)
	for _, p := range good {
		if len(p) > width {
			width = len(p)
		}
	}
	if wantSize > int64(width) {
		return nil, model.New(model.CodeUnrecoverable, "block wider than parity window")
	}
	out := make([]byte, width)
	copy(out, parity)
	for _, p := range good {
		for i := range p {
			out[i] ^= p[i]
		}
	}
	return out[:wantSize], nil
}

// XorParity computes the fixed-width, zero-padded parity for one window. The
// width is the longest block; shorter blocks contribute zero bytes past their
// end, which makes single-block reconstruction length-exact.
func XorParity(blocks [][]byte) []byte {
	width := 0
	for _, p := range blocks {
		if len(p) > width {
			width = len(p)
		}
	}
	out := make([]byte, width)
	for _, p := range blocks {
		for i := range p {
			out[i] ^= p[i]
		}
	}
	return out
}

// groupDigest hashes the group's expected coordinates and promised hashes so
// the journal can tell unchanged input from changed input.
func groupDigest(g *group) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%d\n", g.trackID, g.rendition, g.window)
	for _, m := range g.members {
		fmt.Fprintf(h, "%s|%d|%s\n", m.coord, m.wantSize, m.wantHash)
	}
	if g.parity != nil {
		fmt.Fprintf(h, "parity|%d|%s\n", g.parity.Size, g.parity.Hash)
	}
	return hex.EncodeToString(h.Sum(nil))
}
