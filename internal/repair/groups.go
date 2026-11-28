package repair

import (
	"fmt"

	"archivist/internal/demux"
)

// collectGroups expands manifest expectations into window groups and joins
// the payload records and parity blocks actually present in the bundle.
func collectGroups(b *demux.Bundle) ([]*group, error) {
	index := map[string]*group{}
	var order []string
	get := func(trackID, rendition string, window int64) *group {
		key := GroupKey(trackID, rendition, window)
		g, ok := index[key]
		if !ok {
			g = &group{trackID: trackID, rendition: rendition, window: window}
			index[key] = g
			order = append(order, key)
		}
		return g
	}
	// Expected membership comes from the manifest, including lost frames.
	for _, fm := range b.Manifest.Frames {
		g := get(fm.TrackID, fm.Rendition, fm.Window)
		g.members = append(g.members, &member{
			coord:    fmt.Sprintf("frame/%s/%s/%d", fm.TrackID, fm.Rendition, fm.Seq),
			seq:      fm.Seq, pts: fm.PTS, duration: fm.Duration,
			wantHash: fm.Hash, wantSize: fm.Size,
		})
	}
	for _, am := range b.Manifest.Audio {
		g := get(am.TrackID, "", am.Window)
		g.members = append(g.members, &member{
			coord:       fmt.Sprintf("audio/%s/%d", am.TrackID, am.Seq),
			seq:         am.Seq, pts: am.PTS,
			sampleStart: am.SampleStart, sampleCount: am.SampleCount,
			wantHash:    am.Hash, wantSize: am.Size,
		})
	}
	// Join present payload records onto their expected member.
	for _, r := range b.Records {
		switch r.Kind {
		case demux.KindFrame:
			if g := index[GroupKey(r.TrackID, r.Rendition, r.Window)]; g != nil {
				for _, m := range g.members {
					if m.coord == fmt.Sprintf("frame/%s/%s/%d", r.TrackID, r.Rendition, r.Seq) {
						m.record = r
					}
				}
			}
		case demux.KindAudio:
			if g := index[GroupKey(r.TrackID, "", r.Window)]; g != nil {
				for _, m := range g.members {
					if m.coord == fmt.Sprintf("audio/%s/%d", r.TrackID, r.Seq) {
						m.record = r
					}
				}
			}
		case demux.KindParity:
			rend := r.Rendition
			if rend == "audio" {
				rend = "" // audio groups are keyed with an empty rendition
			}
			g := get(r.TrackID, rend, r.Window)
			g.parity = r
		}
	}
	out := make([]*group, 0, len(order))
	for _, key := range order {
		out = append(out, index[key])
	}
	return out, nil
}

// containsRecord checks pointer identity to avoid duplicate attachment.
func containsRecord(rs []*demux.Record, target *demux.Record) bool {
	for _, r := range rs {
		if r == target {
			return true
		}
	}
	return false
}
