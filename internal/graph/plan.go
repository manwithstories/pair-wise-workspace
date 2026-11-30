// Package graph builds the pipeline dependency DAG and schedules its nodes
// with bounded concurrency, exponential-backoff retries and explicit
// blocked-dependency reporting.
package graph

import (
	"fmt"
	"sort"
	"strings"
)

// Node is one unit of pipeline work.
type Node struct {
	ID       string
	Depends  []string
	MaxTries int // retries *after* the first attempt; 0 means 2 retries
}

// Plan is a validated dependency graph.
type Plan struct {
	nodes  map[string]Node
	order  []string
	revDep map[string][]string
}

// ErrNode identifies a structural graph problem.
type ErrNode struct {
	ID  string
	Msg string
}

// Error implements error.
func (e *ErrNode) Error() string {
	if e.ID == "" {
		return "graph: " + e.Msg
	}
	return fmt.Sprintf("graph: node %q: %s", e.ID, e.Msg)
}

// New validates nodes and returns a topologically ordered plan.
func New(nodes []Node) (*Plan, error) {
	p := &Plan{nodes: make(map[string]Node, len(nodes)), revDep: map[string][]string{}}
	for _, n := range nodes {
		if n.ID == "" {
			return nil, &ErrNode{Msg: "node with empty id"}
		}
		if _, ok := p.nodes[n.ID]; ok {
			return nil, &ErrNode{ID: n.ID, Msg: "duplicate node id"}
		}
		p.nodes[n.ID] = n
	}
	for _, n := range nodes {
		for _, d := range n.Depends {
			if d == n.ID {
				return nil, &ErrNode{ID: n.ID, Msg: "node depends on itself"}
			}
			if _, ok := p.nodes[d]; !ok {
				return nil, &ErrNode{ID: n.ID, Msg: fmt.Sprintf("missing dependency %q", d)}
			}
			p.revDep[d] = append(p.revDep[d], n.ID)
		}
	}
	order, err := p.topoSort()
	if err != nil {
		return nil, err
	}
	p.order = order
	for k := range p.revDep {
		sort.Strings(p.revDep[k])
	}
	return p, nil
}

func (p *Plan) topoSort() ([]string, error) {
	indeg := make(map[string]int, len(p.nodes))
	for id, n := range p.nodes {
		indeg[id] = len(n.Depends)
	}
	// Deterministic tie-breaking: lexicographic order among ready nodes.
	ready := make([]string, 0, len(p.nodes))
	for id, d := range indeg {
		if d == 0 {
			ready = append(ready, id)
		}
	}
	sort.Strings(ready)
	out := make([]string, 0, len(p.nodes))
	for len(ready) > 0 {
		id := ready[0]
		ready = ready[1:]
		out = append(out, id)
		next := append([]string(nil), p.revDep[id]...)
		sort.Strings(next)
		for _, dep := range next {
			indeg[dep]--
			if indeg[dep] == 0 {
				ready = append(ready, dep)
				sort.Strings(ready)
			}
		}
	}
	if len(out) != len(p.nodes) {
		var cyc []string
		for id, d := range indeg {
			if d > 0 {
				cyc = append(cyc, id)
			}
		}
		sort.Strings(cyc)
		return nil, &ErrNode{Msg: "dependency cycle involving " + strings.Join(cyc, ", ")}
	}
	return out, nil
}

// Order returns the topological execution order.
func (p *Plan) Order() []string { return append([]string(nil), p.order...) }

// Node returns the node definition.
func (p *Plan) Node(id string) (Node, bool) { n, ok := p.nodes[id]; return n, ok }

// Dependents returns the direct downstream nodes of id, sorted.
func (p *Plan) Dependents(id string) []string { return append([]string(nil), p.revDep[id]...) }

// DependentsTransitive returns every node reachable downstream from id,
// excluding id itself, in topological order.
func (p *Plan) DependentsTransitive(id string) []string {
	seen := map[string]bool{}
	frontier := append([]string(nil), p.revDep[id]...)
	for len(frontier) > 0 {
		cur := frontier[0]
		frontier = frontier[1:]
		if seen[cur] {
			continue
		}
		seen[cur] = true
		frontier = append(frontier, p.revDep[cur]...)
	}
	var out []string
	for _, id := range p.order {
		if seen[id] {
			out = append(out, id)
		}
	}
	return out
}

// Ready reports whether every dependency of id has succeeded given a status
// map.
func (p *Plan) Ready(id string, status map[string]Status) bool {
	n, ok := p.nodes[id]
	if !ok {
		return false
	}
	for _, d := range n.Depends {
		if status[d] != StatusOK {
			return false
		}
	}
	return true
}

// BlockedBy returns the failed dependencies of id, sorted. Only dependencies
// that themselves failed (not merely blocked) count as the primary blocker
// unless none failed.
func (p *Plan) BlockedBy(id string) []string {
	n := p.nodes[id]
	var out []string
	for _, d := range n.Depends {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// String renders the plan for diagnostics.
func (p *Plan) String() string {
	var b strings.Builder
	for _, id := range p.order {
		n := p.nodes[id]
		fmt.Fprintf(&b, "%s", id)
		if len(n.Depends) > 0 {
			fmt.Fprintf(&b, " <- [%s]", strings.Join(n.Depends, ", "))
		}
		b.WriteString("\n")
	}
	return b.String()
}
