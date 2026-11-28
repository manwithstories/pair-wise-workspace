// Package repair unifies per-track clocks onto the global timeline and
// locates timed metadata. Repairs happen only when the constraint is
// unique; ambiguous items are marked unlocated, never given a fabricated
// timestamp.
package repair

import (
	"sort"

	"mediarc/internal/media"
	"mediarc/internal/scan"
)

// repairedTrack holds per-sample global ticks for one track.
type repairedTrack struct {
	track *media.Track
	ticks []media.Ticks // presentation tick per sample, on GlobalScale
	durs  []media.Ticks
	ok    bool
}

// Solve repairs the scan result into a unified timeline. Tracks are
// processed in dependency order so upstream sample clocks are resolved
// before dependent metadata is located. A dependency cycle aborts the
// solve: no partial timeline is returned.
func Solve(sc *scan.Result) (*media.Timeline, error) {
	g := media.NewGraph()
	for _, t := range sc.Tracks {
		g.AddTrack(t.ID)
	}
	for _, t := range sc.Tracks {
		for _, dep := range t.DependsOn {
			g.Depend(t.ID, dep)
		}
	}
	order, err := g.TopoOrder()
	if err != nil {
		sc.Faults.Add(media.FaultGraphCycle, 0, -1, -1, -1, err.Error())
		return nil, err
	}

	repaired := map[uint32]*repairedTrack{}
	for _, id := range order {
		t := sc.Track(id)
		if t == nil {
			continue
		}
		rt := &repairedTrack{track: t, ok: true}
		// A track whose dependency failed cannot be located uniquely.
		for _, dep := range t.DependsOn {
			if dr, ok := repaired[dep]; ok && !dr.ok {
				rt.ok = false
			}
		}
		if rt.ok {
			rt.ticks = make([]media.Ticks, len(t.Samples))
			rt.durs = make([]media.Ticks, len(t.Samples))
			for i, s := range t.Samples {
				pts := s.DTS + int64(s.CTO)
				if t.HasEdit {
					pts -= t.EditMediaTime
				}
				gtick, err := media.Rescale(pts, t.Timescale, media.GlobalScale)
				if err != nil {
					sc.Faults.Add(media.FaultTimescaleOverflow, t.ID, s.Fragment, s.Offset, -1,
						"sample time overflows the global clock")
					rt.ok = false
					break
				}
				gdur, err := media.Rescale(int64(s.Duration), t.Timescale, media.GlobalScale)
				if err != nil {
					sc.Faults.Add(media.FaultTimescaleOverflow, t.ID, s.Fragment, s.Offset, -1,
						"sample duration overflows the global clock")
					rt.ok = false
					break
				}
				rt.ticks[i] = media.Ticks(gtick)
				rt.durs[i] = media.Ticks(gdur)
			}
		}
		repaired[id] = rt
	}

	tl := &media.Timeline{Tracks: sc.Tracks, Faults: sc.Faults}
	var duration media.Ticks
	for _, rt := range repaired {
		if !rt.ok {
			continue
		}
		for i := range rt.ticks {
			if end := rt.ticks[i] + rt.durs[i]; end > duration {
				duration = end
			}
		}
	}

	for _, id := range order {
		rt := repaired[id]
		if rt == nil {
			continue
		}
		switch rt.track.Handler {
		case "vide":
			solveKeyframes(sc, rt, tl)
			emitSampleEvents(rt, tl, media.EventSEI, func(s media.Sample) bool { return s.HasSEI })
		case "sbtl":
			emitSampleEvents(rt, tl, media.EventSubtitle, func(media.Sample) bool { return true })
		case "text":
			emitSampleEvents(rt, tl, media.EventChapter, func(media.Sample) bool { return true })
		case "meta":
			emitSampleEvents(rt, tl, media.EventID3, func(media.Sample) bool { return true })
		}
	}
	emitEmsgEvents(sc, tl, duration)

	// Deterministic order and stable IDs.
	sort.Slice(tl.Events, func(i, j int) bool {
		a, b := tl.Events[i], tl.Events[j]
		if a.Tick != b.Tick {
			return a.Tick < b.Tick
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.TrackID != b.TrackID {
			return a.TrackID < b.TrackID
		}
		return a.Sample.Offset < b.Sample.Offset
	})
	for i := range tl.Events {
		tl.Events[i].ID = eventID(i)
	}
	sort.Slice(tl.Keyframes, func(i, j int) bool { return tl.Keyframes[i].Tick < tl.Keyframes[j].Tick })

	// Anything the solver could not heal is explicitly unresolved.
	for i, g := range sc.Faults.All() {
		if g.State == media.GapOpen {
			sc.Faults.SetState(i, media.GapUnresolved)
		}
	}
	return tl, nil
}

func eventID(i int) string {
	return "E" + string([]byte{
		byte('0' + (i/100000)%10), byte('0' + (i/10000)%10), byte('0' + (i/1000)%10),
		byte('0' + (i/100)%10), byte('0' + (i/10)%10), byte('0' + i%10),
	})
}

// emitSampleEvents creates one event per matching sample. Samples on a
// broken clock produce unlocated events, never fabricated times.
func emitSampleEvents(rt *repairedTrack, tl *media.Timeline, kind media.EventKind, match func(media.Sample) bool) {
	for i, s := range rt.track.Samples {
		if !match(s) {
			continue
		}
		ev := media.Event{
			Kind:    kind,
			TrackID: rt.track.ID,
			Label:   s.Text,
			Sample: media.SampleRef{
				TrackID:  rt.track.ID,
				Fragment: s.Fragment,
				Index:    s.Index,
				Offset:   s.Offset,
				Size:     s.Size,
				SHA256:   s.SHA256,
			},
		}
		if rt.ok {
			ev.Located = true
			ev.Tick = rt.ticks[i]
			ev.Duration = rt.durs[i]
		}
		tl.Events = append(tl.Events, ev)
	}
}

// emitEmsgEvents locates emsg boxes on the global clock. Boxes whose
// presentation time falls outside the movie are reported as faults.
func emitEmsgEvents(sc *scan.Result, tl *media.Timeline, duration media.Ticks) {
	for _, em := range sc.Emsgs {
		if em.Version != 1 {
			sc.Faults.Add(media.FaultAmbiguousTime, 0, em.Fragment, em.Offset, -1,
				"emsg version 0 without a fragment anchor cannot be located uniquely")
			tl.Events = append(tl.Events, media.Event{
				Kind: media.EventEmsg, Label: em.Message,
				Sample: media.SampleRef{Fragment: em.Fragment, Index: -1, Offset: em.Offset, Size: em.Size, SHA256: em.SHA256},
			})
			continue
		}
		tick, err := media.Rescale(int64(em.PresentationTime), media.Timescale(em.Timescale), media.GlobalScale)
		if err != nil {
			sc.Faults.Add(media.FaultTimescaleOverflow, 0, em.Fragment, em.Offset, -1,
				"emsg presentation time overflows the global clock")
			continue
		}
		dur, _ := media.Rescale(int64(em.Duration), media.Timescale(em.Timescale), media.GlobalScale)
		t := media.Ticks(tick)
		if t < 0 || t > duration {
			sc.Faults.Add(media.FaultEmsgOutOfRange, 0, em.Fragment, em.Offset, -1,
				"emsg presentation time outside the movie")
			continue
		}
		tl.Events = append(tl.Events, media.Event{
			Kind: media.EventEmsg, Located: true, Tick: t, Duration: media.Ticks(dur),
			Label: em.Message,
			Sample: media.SampleRef{Fragment: em.Fragment, Index: -1, Offset: em.Offset, Size: em.Size, SHA256: em.SHA256},
		})
	}
}

// solveKeyframes builds the verified keyframe list for one video track.
// Candidates come from stss, sidx or — when both are missing — rebuilt from
// sample sync flags; every candidate is cross-checked against AVC IDR
// marks, and conflicts go to the fault list.
func solveKeyframes(sc *scan.Result, rt *repairedTrack, tl *media.Timeline) {
	t := rt.track
	if !rt.ok {
		return
	}
	// Candidates are the union of every available sync source: stss, sidx
	// SAP declarations and sample sync flags. When neither stss nor sidx
	// exists this union is exactly the rebuild from sample flags.
	candidates := map[int]bool{}
	if t.StssPresent {
		for _, idx := range t.Stss {
			candidates[idx] = true
		}
	}
	if t.SidxPresent {
		fragFirst := map[int]int{}
		for i, s := range t.Samples {
			if _, ok := fragFirst[s.Fragment]; !ok {
				fragFirst[s.Fragment] = i
			}
		}
		for _, frag := range t.SidxSAPs {
			if i, ok := fragFirst[frag]; ok {
				candidates[i] = true
			}
		}
	}
	for i, s := range t.Samples {
		if s.Sync {
			candidates[i] = true
		}
	}
	if !t.StssPresent && !t.SidxPresent {
		// Missing sync index: the rebuild above is the recovery.
		for i, g := range sc.Faults.All() {
			if g.Code == media.FaultMissingSyncIndex && g.TrackID == t.ID && g.State == media.GapOpen {
				if len(candidates) > 0 {
					sc.Faults.SetState(i, media.GapRecovered)
				}
			}
		}
	}
	// IDR cross-check in both directions.
	for i, s := range t.Samples {
		if candidates[i] && !s.HasIDR {
			sc.Faults.Add(media.FaultKeyframeConflict, t.ID, s.Fragment, s.Offset, -1,
				"sync flag set but no IDR slice in sample")
			delete(candidates, i)
		}
		if !candidates[i] && s.HasIDR {
			sc.Faults.Add(media.FaultKeyframeConflict, t.ID, s.Fragment, s.Offset, -1,
				"IDR slice present but sample not marked as sync")
		}
	}
	for i := range candidates {
		s := t.Samples[i]
		tl.Keyframes = append(tl.Keyframes, media.Keyframe{
			Tick: rt.ticks[i],
			Sample: media.SampleRef{
				TrackID: t.ID, Fragment: s.Fragment, Index: s.Index,
				Offset: s.Offset, Size: s.Size, SHA256: s.SHA256,
			},
		})
	}
}
