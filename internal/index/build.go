package index

import (
	"sort"

	"mediarc/internal/media"
)

// Index is the random-access index over one repaired timeline.
type Index struct {
	Version     uint32
	Fingerprint [32]byte
	Events      []media.Event    // located events by tick, then unlocated
	Keyframes   []media.Keyframe // by tick
	Gaps        []media.Gap      // all gaps, unresolved ones explicitly listed
}

// Build creates the index from a repaired timeline. The input fingerprint
// binds the index to its source bytes.
func Build(tl *media.Timeline, fingerprint [32]byte) *Index {
	ix := &Index{
		Version:     Version,
		Fingerprint: fingerprint,
		Gaps:        tl.Faults.All(),
	}
	ix.Events = append(ix.Events, tl.Events...)
	sort.SliceStable(ix.Events, func(i, j int) bool {
		a, b := ix.Events[i], ix.Events[j]
		if a.Located != b.Located {
			return a.Located // located first
		}
		if a.Tick != b.Tick {
			return a.Tick < b.Tick
		}
		return a.ID < b.ID
	})
	ix.Keyframes = append(ix.Keyframes, tl.Keyframes...)
	sort.Slice(ix.Keyframes, func(i, j int) bool {
		return ix.Keyframes[i].Tick < ix.Keyframes[j].Tick
	})
	return ix
}
