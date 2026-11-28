package media

import (
	"fmt"
	"sort"
	"strings"
)

// Graph is a directed track dependency graph. An edge a -> b means track a
// depends on track b, so b must be repaired before a.
type Graph struct {
	nodes []uint32
	edges map[uint32][]uint32
}

func NewGraph() *Graph { return &Graph{edges: map[uint32][]uint32{}} }

// AddTrack registers a track. Registration order is irrelevant; all
// traversals are sorted for determinism.
func (g *Graph) AddTrack(id uint32) {
	if _, ok := g.edges[id]; !ok {
		g.nodes = append(g.nodes, id)
		g.edges[id] = nil
	}
}

// Depend records that track id depends on track on.
func (g *Graph) Depend(id, on uint32) {
	g.AddTrack(id)
	g.AddTrack(on)
	g.edges[id] = append(g.edges[id], on)
}

// CycleError reports the tracks and edges that form a dependency cycle.
// When it is returned no partial output may be emitted.
type CycleError struct {
	Tracks []uint32
	Edges  [][2]uint32
}

func (e *CycleError) Error() string {
	tr := make([]string, len(e.Tracks))
	for i, t := range e.Tracks {
		tr[i] = fmt.Sprintf("track=%d", t)
	}
	ed := make([]string, len(e.Edges))
	for i, p := range e.Edges {
		ed[i] = fmt.Sprintf("%d->%d", p[0], p[1])
	}
	return fmt.Sprintf("track dependency cycle: tracks=[%s] edges=[%s]",
		strings.Join(tr, ","), strings.Join(ed, ","))
}

// TopoOrder returns track IDs with dependencies first (Kahn's algorithm,
// ties broken by ascending track ID for determinism). On a cycle it returns
// a CycleError naming every remaining track and edge.
func (g *Graph) TopoOrder() ([]uint32, error) {
	indeg := map[uint32]int{}
	rev := map[uint32][]uint32{} // dependency -> dependents
	for _, n := range g.nodes {
		indeg[n] += 0
	}
	for a, deps := range g.edges {
		for _, b := range deps {
			indeg[a]++
			rev[b] = append(rev[b], a)
		}
	}
	var ready []uint32
	for _, n := range g.nodes {
		if indeg[n] == 0 {
			ready = append(ready, n)
		}
	}
	sort.Slice(ready, func(i, j int) bool { return ready[i] < ready[j] })
	var order []uint32
	for len(ready) > 0 {
		n := ready[0]
		ready = ready[1:]
		order = append(order, n)
		next := append([]uint32(nil), rev[n]...)
		sort.Slice(next, func(i, j int) bool { return next[i] < next[j] })
		for _, m := range next {
			indeg[m]--
			if indeg[m] == 0 {
				ready = append(ready, m)
				sort.Slice(ready, func(i, j int) bool { return ready[i] < ready[j] })
			}
		}
	}
	if len(order) == len(g.nodes) {
		return order, nil
	}
	ce := &CycleError{}
	remaining := map[uint32]bool{}
	for _, n := range g.nodes {
		if indeg[n] > 0 {
			remaining[n] = true
			ce.Tracks = append(ce.Tracks, n)
		}
	}
	sort.Slice(ce.Tracks, func(i, j int) bool { return ce.Tracks[i] < ce.Tracks[j] })
	for a, deps := range g.edges {
		for _, b := range deps {
			if remaining[a] && remaining[b] {
				ce.Edges = append(ce.Edges, [2]uint32{a, b})
			}
		}
	}
	sort.Slice(ce.Edges, func(i, j int) bool {
		if ce.Edges[i][0] != ce.Edges[j][0] {
			return ce.Edges[i][0] < ce.Edges[j][0]
		}
		return ce.Edges[i][1] < ce.Edges[j][1]
	})
	return nil, ce
}
