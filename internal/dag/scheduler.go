package dag

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"bcast/internal/fault"
)

// Node is one unit of work in the pipeline graph.
type Node struct {
	ID   string
	Deps []string
	// Key is the content key for idempotency; ID is used when empty.
	Key string
	// MaxAttempts overrides the scheduler default when positive.
	MaxAttempts int
	// Run executes the node and returns a hash of its outputs.
	Run func(ctx context.Context) (outputHash string, err error)
}

// Report summarizes one scheduler run.
type Report struct {
	Completed    []string       // nodes that ran to completion this run
	Skipped      []string       // nodes satisfied by the journal
	Blocked      []string       // nodes not run because a dependency failed
	FirstBlocked string         // first blocked node in topological order
	Attempts     map[string]int // run attempts per node, including retries
	Duplicates   int            // duplicate completions detected
	Err          error          // the root failure, nil on success
}

// Scheduler runs nodes in dependency order with bounded concurrency.
type Scheduler struct {
	nodes       []Node
	index       map[string]int
	dependents  map[string][]string
	j           *Journal
	parallelism int
	maxAttempts int
}

func NewScheduler(j *Journal, parallelism, maxAttempts int, nodes ...Node) (*Scheduler, error) {
	if parallelism < 1 {
		parallelism = 1
	}
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	s := &Scheduler{
		j: j, parallelism: parallelism, maxAttempts: maxAttempts,
		index: make(map[string]int), dependents: make(map[string][]string),
	}
	for _, n := range nodes {
		if _, dup := s.index[n.ID]; dup {
			return nil, fmt.Errorf("dag: duplicate node id %q", n.ID)
		}
		s.index[n.ID] = len(s.nodes)
		s.nodes = append(s.nodes, n)
	}
	for _, n := range nodes {
		for _, d := range n.Deps {
			if _, ok := s.index[d]; !ok {
				return nil, fmt.Errorf("dag: node %q depends on unknown node %q", n.ID, d)
			}
			s.dependents[d] = append(s.dependents[d], n.ID)
		}
	}
	if _, err := s.topoOrder(); err != nil {
		return nil, err
	}
	return s, nil
}

// topoOrder returns node IDs in Kahn topological order, or an error if the
// graph has a cycle.
func (s *Scheduler) topoOrder() ([]string, error) {
	indeg := make(map[string]int, len(s.nodes))
	for _, n := range s.nodes {
		indeg[n.ID] = len(n.Deps)
	}
	var queue []string
	for _, n := range s.nodes {
		if indeg[n.ID] == 0 {
			queue = append(queue, n.ID)
		}
	}
	var order []string
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		order = append(order, id)
		for _, dep := range s.dependents[id] {
			indeg[dep]--
			if indeg[dep] == 0 {
				queue = append(queue, dep)
			}
		}
	}
	if len(order) != len(s.nodes) {
		return nil, fmt.Errorf("dag: dependency cycle detected")
	}
	return order, nil
}

const (
	stPending = iota
	stRunning
	stDone
	stFailed
	stBlocked
)

// Run executes the graph: ready nodes run concurrently up to the
// parallelism bound, each with retries. A node whose key is already done in
// the journal is skipped, so reruns never append duplicate output. On
// failure the dependent subtree is reported blocked in topological order.
func (s *Scheduler) Run(ctx context.Context) *Report {
	rep := &Report{Attempts: make(map[string]int)}
	order, _ := s.topoOrder()

	state := make(map[string]int, len(s.nodes))
	pendingDeps := make(map[string]int, len(s.nodes))
	for _, n := range s.nodes {
		pendingDeps[n.ID] = len(n.Deps)
	}

	type result struct {
		id       string
		attempts int
		err      error
	}
	results := make(chan result, len(s.nodes))
	sem := make(chan struct{}, s.parallelism)
	var wg sync.WaitGroup
	running := 0

	// markBlocked blocks every pending transitive dependent of id.
	var markBlocked func(id string)
	markBlocked = func(id string) {
		for _, dep := range s.dependents[id] {
			if state[dep] == stPending {
				state[dep] = stBlocked
				markBlocked(dep)
			}
		}
	}

	var ready func(id string)
	ready = func(id string) {
		n := s.nodes[s.index[id]]
		key := n.Key
		if key == "" {
			key = n.ID
		}
		if _, ok := s.j.Done(key); ok {
			rep.Skipped = append(rep.Skipped, id)
			state[id] = stDone
			for _, dep := range s.dependents[id] {
				pendingDeps[dep]--
				if pendingDeps[dep] == 0 && state[dep] == stPending {
					ready(dep)
				}
			}
			return
		}
		state[id] = stRunning // guard against double launches
		running++
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			hash, attempts, err := s.runWithRetry(ctx, n, key)
			if err == nil {
				var dup bool
				dup, err = s.j.Mark(key, hash, attempts)
				if dup {
					rep.Duplicates++
				}
			}
			results <- result{id: id, attempts: attempts, err: err}
		}()
	}

	for _, n := range s.nodes {
		if pendingDeps[n.ID] == 0 && state[n.ID] == stPending {
			ready(n.ID)
		}
	}
	for done := 0; done < running; {
		r := <-results
		done++
		rep.Attempts[r.id] = r.attempts
		if r.err != nil {
			state[r.id] = stFailed
			if rep.Err == nil {
				rep.Err = r.err
			}
			markBlocked(r.id)
			continue
		}
		state[r.id] = stDone
		rep.Completed = append(rep.Completed, r.id)
		for _, dep := range s.dependents[r.id] {
			pendingDeps[dep]--
			if pendingDeps[dep] == 0 && state[dep] == stPending {
				ready(dep)
			}
		}
	}
	wg.Wait()

	// Report blocked nodes in topological order; the first one is the
	// dependency that operations must fix first. Completed and skipped
	// lists are sorted so reports are deterministic across runs.
	blockedSet := make(map[string]bool)
	for id, st := range state {
		if st == stBlocked || st == stFailed {
			blockedSet[id] = true
		}
	}
	for _, id := range order {
		if blockedSet[id] {
			rep.Blocked = append(rep.Blocked, id)
			if rep.FirstBlocked == "" {
				rep.FirstBlocked = id
			}
		}
	}
	sort.Strings(rep.Completed)
	sort.Strings(rep.Skipped)
	return rep
}

// runWithRetry runs one node, retrying transient local I/O failures up to
// its attempt budget. Deterministic media faults are not retried. Failing
// nodes leave a checkpoint in the journal for the next run.
func (s *Scheduler) runWithRetry(ctx context.Context, n Node, key string) (string, int, error) {
	budget := n.MaxAttempts
	if budget < 1 {
		budget = s.maxAttempts
	}
	var last error
	for attempt := 1; attempt <= budget; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", attempt, err
		}
		hash, err := n.Run(ctx)
		if err == nil {
			return hash, attempt, nil
		}
		last = err
		if !errors.Is(err, context.DeadlineExceeded) && !fault.Is(err, fault.KindIO) {
			// Deterministic media fault: retrying cannot help.
			_ = s.j.SetCheckpoint(key, fmt.Sprintf("failed after %d attempt(s): %v", attempt, last))
			return "", attempt, last
		}
	}
	_ = s.j.SetCheckpoint(key, fmt.Sprintf("failed after %d attempt(s): %v", budget, last))
	return "", budget, last
}
