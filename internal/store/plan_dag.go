package store

import (
	"fmt"
	"strings"
)

// ValidatePlanDAG verifies that threads form a valid acyclic dependency graph:
// - non-empty IDs must be unique;
// - every dependency in thread.Deps must reference an existing thread ID;
// - no dependency cycles (including self-dependencies) are permitted.
func ValidatePlanDAG(threads []PlanThread) error {
	if len(threads) == 0 {
		return nil
	}

	nodes := make(map[string]PlanThread, len(threads))
	order := make([]string, 0, len(threads))
	for i, t := range threads {
		id := strings.TrimSpace(t.ID)
		if id == "" {
			if len(t.Deps) > 0 {
				return fmt.Errorf("%w: thread at index %d has deps but empty id", ErrInvalidPlanDAG, i)
			}
			continue
		}
		if _, dup := nodes[id]; dup {
			return fmt.Errorf("%w: duplicate thread id %q", ErrInvalidPlanDAG, id)
		}
		nodes[id] = t
		order = append(order, id)
	}

	// Verify all referenced dependency IDs exist.
	for _, id := range order {
		t := nodes[id]
		for _, rawDep := range t.Deps {
			dep := strings.TrimSpace(rawDep)
			if dep == "" {
				continue
			}
			if dep == id {
				return fmt.Errorf("%w: self-dependency cycle on thread %q", ErrInvalidPlanDAG, id)
			}
			if _, ok := nodes[dep]; !ok {
				return fmt.Errorf("%w: thread %q depends on unknown thread %q", ErrInvalidPlanDAG, id, dep)
			}
		}
	}

	// Three-color DFS cycle detection: 0 = unvisited, 1 = visiting, 2 = visited.
	color := make(map[string]int, len(nodes))
	var stack []string

	var dfs func(id string) error
	dfs = func(id string) error {
		color[id] = 1
		stack = append(stack, id)
		for _, rawDep := range nodes[id].Deps {
			dep := strings.TrimSpace(rawDep)
			if dep == "" {
				continue
			}
			switch color[dep] {
			case 1:
				cycleStart := 0
				for idx, s := range stack {
					if s == dep {
						cycleStart = idx
						break
					}
				}
				cyclePath := append(append([]string{}, stack[cycleStart:]...), dep)
				return fmt.Errorf("%w: cycle detected (%s)", ErrInvalidPlanDAG, strings.Join(cyclePath, " -> "))
			case 0:
				if err := dfs(dep); err != nil {
					return err
				}
			}
		}
		stack = stack[:len(stack)-1]
		color[id] = 2
		return nil
	}

	for _, id := range order {
		if color[id] == 0 {
			if err := dfs(id); err != nil {
				return err
			}
		}
	}
	return nil
}

// ComputeReadyThreads returns all threads whose status is "pending" and whose
// dependencies in Deps are all in "done" status, preserving original slice order.
func ComputeReadyThreads(threads []PlanThread) []PlanThread {
	if len(threads) == 0 {
		return nil
	}
	statusByID := make(map[string]string, len(threads))
	for _, t := range threads {
		id := strings.TrimSpace(t.ID)
		if id != "" {
			statusByID[id] = strings.ToLower(strings.TrimSpace(t.Status))
		}
	}

	var ready []PlanThread
	for _, t := range threads {
		if !strings.EqualFold(strings.TrimSpace(t.Status), "pending") {
			continue
		}
		allDone := true
		for _, rawDep := range t.Deps {
			dep := strings.TrimSpace(rawDep)
			if dep == "" {
				continue
			}
			if statusByID[dep] != "done" {
				allDone = false
				break
			}
		}
		if allDone {
			ready = append(ready, t)
		}
	}
	return ready
}
