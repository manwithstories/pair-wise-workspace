// Package dag schedules pipeline stages. Every node is keyed by the digest of
// its inputs, so a repeated run with unchanged inputs reuses the prior result
// and produces the same output digest. Transient failures are retried a
// bounded number of times; when retries are exhausted the first blocking
// dependency is reported instead of a generic failure.
package dag

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"sync"

	"relayforge/internal/timebase"
)

// Result is what a node produces. Digest must be a pure function of the node
// spec and its inputs; engines compare it across runs.
type Result struct {
	Digest string
	Value  any
}

// Inputs maps dependency node ID to its result.
type Inputs map[string]Result

// Node is one schedulable stage.
type Node struct {
	// ID is unique and stable; it is also part of the idempotency key.
	ID string
	// Deps lists node IDs that must finish first.
	Deps []string
	// Spec is static configuration folded into the idempotency key. Changing
	// it forces re-execution even if upstream digests are unchanged.
	Spec string
	// Retries is the number of extra attempts after a transient failure.
	Retries int
	// Run executes the node. It must be deterministic given the inputs.
	Run func(ctx context.Context, in Inputs) (Result, error)
}

// DigestOf is the deterministic idempotency key and output digest for a node
// whose execution produced payload. It covers node ID, spec, every dependency
// digest (sorted) and the payload's own digest.
func DigestOf(id, spec string, deps map[string]string, payload string) string {
	keys := make([]string, 0, len(deps))
	for k := range deps {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	writeField(h, "id", id)
	writeField(h, "spec", spec)
	for _, k := range keys {
		writeField(h, k, deps[k])
	}
	writeField(h, "payload", payload)
	return hex.EncodeToString(h.Sum(nil))
}

func writeField(h interface{ Write([]byte) (int, error) }, name, value string) {
	h.Write([]byte(name))
	h.Write([]byte{0})
	h.Write([]byte(value))
	h.Write([]byte{0})
}

// SumDigests folds a set of named digests into one stable digest.
func SumDigests(named map[string]string) string {
	keys := make([]string, 0, len(named))
	for k := range named {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		writeField(h, k, named[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Stats reports scheduling counters for the demo metrics.
type Stats struct {
	Executed  int `json:"executed"`
	Reused    int `json:"reused"`
	Attempts  int `json:"attempts"`
	Failures  int `json:"failures"`
	Recovered int `json:"recovered"`
}

// NodeState is the outcome for one node.
type NodeState struct {
	ID        string   `json:"id"`
	Digest    string   `json:"digest,omitempty"`
	Attempts  int      `json:"attempts"`
	Reused    bool     `json:"reused"`
	Failed    bool     `json:"failed"`
	Blocked   bool     `json:"blocked"`
	BlockedBy []string `json:"blocked_by,omitempty"`
	Err       string   `json:"error,omitempty"`
}

// Report is the full run outcome.
type Report struct {
	Order   []string             `json:"order"`
	States  map[string]NodeState `json:"states"`
	Root    string               `json:"root_digest"`
	Stats   Stats                `json:"stats"`
	Blocked []string             `json:"blocked,omitempty"`
}

// BlockedError is returned by Run when one or more nodes could not execute,
// because a dependency failed. BlockedBy holds the failed root dependencies in
// stable order; the first entry is the primary blocker.
type BlockedError struct {
	BlockedBy []string
	Causes    []string
}

func (e *BlockedError) Error() string {
	return "blocked_by=" + strings.Join(e.BlockedBy, ",") + ": " + strings.Join(e.Causes, "; ")
}

// Engine holds node definitions and the memo of completed executions. Reuse is
// keyed by (node ID, idempotency key), so a second Run with the same inputs
// performs no work and returns an identical root digest.
type Engine struct {
	mu    sync.Mutex
	nodes map[string]*Node
	order []string
	memo  map[string]Result // nodeID + "\x00" + inputKey
	stats Stats
}

// NewEngine validates node IDs and dependencies and computes a stable
// topological order.
func NewEngine(nodes []*Node) (*Engine, error) {
	e := &Engine{nodes: make(map[string]*Node, len(nodes)), memo: map[string]Result{}}
	for _, n := range nodes {
		if n == nil || n.ID == "" {
			return nil, timebase.New(timebase.StageDAG, "node-invalid", "node with empty ID")
		}
		if _, dup := e.nodes[n.ID]; dup {
			return nil, timebase.New(timebase.StageDAG, "node-duplicate", "node %q declared twice", n.ID)
		}
		if n.Run == nil {
			return nil, timebase.New(timebase.StageDAG, "node-invalid", "node %q has no Run function", n.ID)
		}
		e.nodes[n.ID] = n
	}
	for _, n := range nodes {
		for _, dep := range n.Deps {
			if _, ok := e.nodes[dep]; !ok {
				return nil, timebase.New(timebase.StageDAG, "dep-missing",
					"node %q depends on unknown node %q", n.ID, dep)
			}
		}
	}
	order, err := topoSort(e.nodes)
	if err != nil {
		return nil, err
	}
	e.order = order
	return e, nil
}

// Order returns the stable execution order.
func (e *Engine) Order() []string {
	out := make([]string, len(e.order))
	copy(out, e.order)
	return out
}

// Node returns a definition by ID.
func (e *Engine) Node(id string) (*Node, bool) {
	n, ok := e.nodes[id]
	return n, ok
}

// ResetStats clears counters while keeping the memo, so a repeated run can be
// reported as fully reused.
func (e *Engine) ResetStats() {
	e.mu.Lock()
	e.stats = Stats{}
	e.mu.Unlock()
}

// Run executes every node in topological order. It returns a Report even when
// nodes fail; the error is a *BlockedError (wrapping the first cause) if any
// node could not run.
func (e *Engine) Run(ctx context.Context) (*Report, error) {
	rep := &Report{Order: e.Order(), States: make(map[string]NodeState, len(e.order))}
	results := make(map[string]Result, len(e.order))
	var blockedBy []string
	var causes []string

	for _, id := range e.order {
		node := e.nodes[id]
		blockers := e.blockingDeps(node, results, rep)
		if len(blockers) > 0 {
			rep.States[id] = NodeState{ID: id, Blocked: true, BlockedBy: blockers}
			rep.Blocked = append(rep.Blocked, id)
			for _, b := range blockers {
				if !contains(blockedBy, b) {
					blockedBy = append(blockedBy, b)
				}
			}
			continue
		}
		in := make(Inputs, len(node.Deps))
		depDigests := make(map[string]string, len(node.Deps))
		for _, dep := range node.Deps {
			in[dep] = results[dep]
			depDigests[dep] = results[dep].Digest
		}
		key := e.inputKey(node, depDigests)
		if cached, ok := e.lookup(id, key); ok {
			results[id] = cached
			st := rep.States[id]
			st.ID = id
			st.Digest = cached.Digest
			st.Reused = true
			rep.States[id] = st
			e.mu.Lock()
			e.stats.Reused++
			e.mu.Unlock()
			continue
		}
		res, attempts, recovered, err := e.execute(ctx, node, in)
		st := NodeState{ID: id, Attempts: attempts}
		if err != nil {
			st.Failed = true
			st.Err = err.Error()
			rep.States[id] = st
			rep.Blocked = append(rep.Blocked, id)
			if !contains(blockedBy, id) {
				blockedBy = append(blockedBy, id)
			}
			causes = append(causes, err.Error())
			e.mu.Lock()
			e.stats.Failures++
			e.mu.Unlock()
			continue
		}
		st.Digest = res.Digest
		rep.States[id] = st
		results[id] = res
		e.store(id, key, res)
		e.mu.Lock()
		e.stats.Executed++
		e.stats.Attempts += attempts
		if recovered > 0 {
			e.stats.Recovered += recovered
		}
		e.mu.Unlock()
	}
	root := make(map[string]string, len(rep.Order))
	for id, res := range results {
		root[id] = res.Digest
	}
	rep.Root = SumDigests(root)
	e.mu.Lock()
	rep.Stats = e.stats
	e.mu.Unlock()
	if len(blockedBy) > 0 {
		return rep, &BlockedError{BlockedBy: blockedBy, Causes: causes}
	}
	return rep, nil
}

// blockingDeps lists dependencies with no successful result, transitively
// mapping a blocked dependency to its own blocker so the reported name is the
// node an operator must fix, not its immediate consumer.
func (e *Engine) blockingDeps(node *Node, results map[string]Result, rep *Report) []string {
	var out []string
	for _, dep := range node.Deps {
		if _, ok := results[dep]; ok {
			continue
		}
		if st, ok := rep.States[dep]; ok && st.Blocked && len(st.BlockedBy) > 0 {
			for _, b := range st.BlockedBy {
				if !contains(out, b) {
					out = append(out, b)
				}
			}
			continue
		}
		out = append(out, dep)
	}
	return out
}

func (e *Engine) execute(ctx context.Context, node *Node, in Inputs) (Result, int, int, error) {
	attempts := 0
	recovered := 0
	var lastErr error
	for attempt := 0; attempt <= node.Retries; attempt++ {
		if err := ctx.Err(); err != nil {
			return Result{}, attempts, recovered,
				timebase.Wrap(err, timebase.StageDAG, "cancelled", "node %q", node.ID)
		}
		attempts++
		res, err := node.Run(ctx, in)
		if err == nil {
			if res.Digest == "" {
				return Result{}, attempts, recovered, timebase.New(timebase.StageDAG, "digest-empty",
					"node %q returned an empty digest", node.ID)
			}
			return res, attempts, recovered, nil
		}
		lastErr = err
		if !IsTransient(err) || attempt == node.Retries {
			break
		}
		recovered++
	}
	return Result{}, attempts, recovered,
		timebase.Wrap(lastErr, timebase.StageDAG, "node-failed", "node %q failed after %d attempt(s)", node.ID, attempts)
}

func (e *Engine) inputKey(node *Node, deps map[string]string) string {
	// The input key excludes the node's own output and therefore equals the
	// idempotency key: same deps + same spec => same execution.
	return DigestOf(node.ID, node.Spec, deps, "")
}

func (e *Engine) lookup(id, key string) (Result, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	res, ok := e.memo[id+"\x00"+key]
	return res, ok
}

func (e *Engine) store(id, key string, res Result) {
	e.mu.Lock()
	e.memo[id+"\x00"+key] = res
	e.mu.Unlock()
}

// transientError marks a failure that a retry may resolve (for example a
// dropped local read or a temporarily busy writer).
type transientError struct{ err error }

func (t transientError) Error() string { return t.err.Error() }
func (t transientError) Unwrap() error { return t.err }

// Transient marks err as retryable. A nil error stays nil.
func Transient(err error) error {
	if err == nil {
		return nil
	}
	return transientError{err: err}
}

// IsTransient reports whether err, or anything it wraps, was marked Transient.
func IsTransient(err error) bool {
	var t transientError
	return errors.As(err, &t)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// topoSort produces a deterministic order: Kahn's algorithm with a sorted
// ready set, so nodes at the same level run in lexical ID order.
func topoSort(nodes map[string]*Node) ([]string, error) {
	indeg := make(map[string]int, len(nodes))
	dependents := make(map[string][]string, len(nodes))
	for id, n := range nodes {
		indeg[id] = len(n.Deps)
		for _, d := range n.Deps {
			dependents[d] = append(dependents[d], id)
		}
	}
	for k := range dependents {
		sort.Strings(dependents[k])
	}
	ready := make([]string, 0, len(nodes))
	for id, n := range indeg {
		if n == 0 {
			ready = append(ready, id)
		}
	}
	sort.Strings(ready)
	order := make([]string, 0, len(nodes))
	for len(ready) > 0 {
		id := ready[0]
		ready = ready[1:]
		order = append(order, id)
		for _, dep := range dependents[id] {
			indeg[dep]--
			if indeg[dep] == 0 {
				ready = append(ready, dep)
				sort.Strings(ready)
			}
		}
	}
	if len(order) != len(nodes) {
		var cycle []string
		for id, n := range indeg {
			if n > 0 {
				cycle = append(cycle, id)
			}
		}
		sort.Strings(cycle)
		return nil, timebase.New(timebase.StageDAG, "cycle",
			"dependency cycle among: %s", strings.Join(cycle, ","))
	}
	return order, nil
}
