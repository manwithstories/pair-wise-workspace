package graph

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

// Status is a node's lifecycle state.
type Status string

const (
	StatusPending   Status = "pending"
	StatusRunning   Status = "running"
	StatusOK        Status = "ok"
	StatusFailed    Status = "failed"
	StatusRetrying  Status = "retrying"
	StatusBlocked   Status = "blocked"
	StatusCancelled Status = "cancelled"
)

// Task performs one node's work. Returning an error triggers retry.
type Task func(ctx context.Context) error

// Runner executes a Plan.
type Runner struct {
	Plan  *Plan
	Tasks map[string]Task
	// Concurrency bounds simultaneously running nodes (default 1).
	Concurrency int
	// BackoffBase is the first retry delay (default 10ms); each retry doubles.
	BackoffBase time.Duration
	// BackoffMax caps the delay (default 1s).
	BackoffMax time.Duration
	// Sleep is injectable for tests; defaults to a timer.
	Sleep func(ctx context.Context, d time.Duration) error
}

// NodeResult captures the final state of one node.
type NodeResult struct {
	ID       string
	Status   Status
	Attempts int
	Err      error
	// BlockedBy lists dependencies that failed or were blocked.
	BlockedBy []string
	// Downstream lists nodes that were not executed because of this node.
	Downstream []string
	Duration   time.Duration
	// Retries is the number of retries performed for this node.
	Retries int
}

// Report is the complete outcome of a run.
type Report struct {
	Results map[string]*NodeResult
	Order   []string
	// FirstBlocked is the earliest permanently failed node, or "".
	FirstBlocked string
	// BlockedDownstream lists nodes that never ran because of FirstBlocked.
	BlockedDownstream []string
	Retries           int
	MaxParallel       int
	Latencies         map[string]time.Duration
}

// Err returns an aggregate error if any node failed.
func (r *Report) Err() error {
	if r.FirstBlocked == "" {
		return nil
	}
	res := r.Results[r.FirstBlocked]
	if res == nil || res.Err == nil {
		return fmt.Errorf("graph: node %q failed", r.FirstBlocked)
	}
	return fmt.Errorf("graph: node %q failed: %w", r.FirstBlocked, res.Err)
}

// Succeeded reports whether every node reached StatusOK.
func (r *Report) Succeeded() bool { return r.FirstBlocked == "" }

// Run executes the plan. Nodes whose dependencies failed are blocked and
// never executed; their transitive downstream is reported as unexecuted.
func (rn *Runner) Run(ctx context.Context) *Report {
	if rn.Concurrency <= 0 {
		rn.Concurrency = 1
	}
	if rn.BackoffBase <= 0 {
		rn.BackoffBase = 10 * time.Millisecond
	}
	if rn.BackoffMax <= 0 {
		rn.BackoffMax = time.Second
	}
	if rn.Sleep == nil {
		rn.Sleep = sleepCtx
	}
	plan := rn.Plan
	order := plan.Order()
	rep := &Report{Results: map[string]*NodeResult{}, Latencies: map[string]time.Duration{}, Order: order}

	var mu sync.Mutex
	status := make(map[string]Status, len(order))
	for _, id := range order {
		status[id] = StatusPending
		rep.Results[id] = &NodeResult{ID: id, Status: StatusPending}
	}
	done := make(chan string, len(order))
	running := 0
	finished := 0

	// launch starts a node's worker; it must be called without holding mu.
	launch := func(id string) {
		mu.Lock()
		status[id] = StatusRunning
		rep.Results[id].Status = StatusRunning
		running++
		if running > rep.MaxParallel {
			rep.MaxParallel = running
		}
		mu.Unlock()

		go func() {
			start := time.Now()
			res := rep.Results[id]
			maxTries := plan.nodes[id].MaxTries
			if maxTries < 0 {
				maxTries = 0
			}
			attempts := 0
			var lastErr error
			for {
				attempts++
				if fn := rn.Tasks[id]; fn != nil {
					lastErr = fn(ctx)
				} else {
					lastErr = errors.New("no task registered")
				}
				if lastErr == nil || ctx.Err() != nil || attempts > maxTries {
					break
				}
				mu.Lock()
				rep.Retries++
				status[id] = StatusRetrying
				res.Status = StatusRetrying
				res.Retries = attempts
				mu.Unlock()
				d := rn.BackoffBase << (attempts - 1)
				if d > rn.BackoffMax || d <= 0 {
					d = rn.BackoffMax
				}
				if err := rn.Sleep(ctx, d); err != nil {
					break
				}
			}
			mu.Lock()
			res.Attempts = attempts
			res.Duration = time.Since(start)
			switch {
			case lastErr == nil:
				res.Status = StatusOK
				status[id] = StatusOK
				rep.Latencies[id] = res.Duration
			case ctx.Err() != nil && !errors.Is(lastErr, ctx.Err()):
				res.Err = lastErr
				res.Status = StatusCancelled
				status[id] = StatusCancelled
			default:
				res.Err = lastErr
				res.Status = StatusFailed
				status[id] = StatusFailed
			}
			running--
			mu.Unlock()
			done <- id
		}()
	}

	// settle brings ready pending nodes to running. It is called while mu is
	// held by the caller only to read state; launches happen after unlocking.
	pickReady := func() []string {
		var ready []string
		for _, id := range order {
			if status[id] != StatusPending {
				continue
			}
			if plan.Ready(id, status) {
				ready = append(ready, id)
			}
		}
		return ready
	}

	for finished < len(order) {
		var toLaunch []string
		mu.Lock()
		for _, id := range pickReady() {
			if running >= rn.Concurrency {
				break
			}
			toLaunch = append(toLaunch, id)
			running++
			status[id] = StatusRunning
			rep.Results[id].Status = StatusRunning
			if running > rep.MaxParallel {
				rep.MaxParallel = running
			}
		}
		running -= len(toLaunch) // launch() re-increments
		idle := running == 0
		mu.Unlock()
		for _, id := range toLaunch {
			launch(id)
		}
		if finished >= len(order) {
			break
		}
		if idle && len(toLaunch) == 0 {
			// Nothing can progress: the remainder is unreachable (all its
			// dependencies failed already). Mark it blocked and report it.
			mu.Lock()
			for _, id := range order {
				if status[id] == StatusPending {
					status[id] = StatusBlocked
					rep.Results[id].Status = StatusBlocked
					rep.Results[id].BlockedBy = rn.failedDeps(id, status)
					finished++
				}
			}
			mu.Unlock()
			break
		}
		id := <-done
		mu.Lock()
		finished++
		switch status[id] {
		case StatusOK:
		case StatusFailed, StatusCancelled:
			// Block every transitive dependent that is still pending.
			for _, dep := range plan.DependentsTransitive(id) {
				if status[dep] == StatusPending {
					status[dep] = StatusBlocked
					rep.Results[dep].Status = StatusBlocked
					finished++
				}
			}
		}
		mu.Unlock()
	}

	mu.Lock()
	defer mu.Unlock()
	for _, id := range order {
		res := rep.Results[id]
		if res.Status == StatusBlocked {
			res.BlockedBy = rn.failedDeps(id, status)
		}
	}
	// First permanently failed node in topological order.
	for _, id := range order {
		if status[id] == StatusFailed || status[id] == StatusCancelled {
			rep.FirstBlocked = id
			break
		}
	}
	if rep.FirstBlocked != "" {
		for _, id := range order {
			if status[id] == StatusBlocked {
				rep.BlockedDownstream = append(rep.BlockedDownstream, id)
			}
		}
		rep.Results[rep.FirstBlocked].Downstream = append([]string(nil), rep.BlockedDownstream...)
	}
	return rep
}

// failedDeps returns the direct dependencies of id that failed or were blocked.
func (rn *Runner) failedDeps(id string, status map[string]Status) []string {
	var out []string
	for _, d := range rn.Plan.nodes[id].Depends {
		switch status[d] {
		case StatusFailed, StatusBlocked, StatusCancelled:
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
