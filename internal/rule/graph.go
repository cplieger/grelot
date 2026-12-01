package rule

import (
	"cmp"
	"fmt"
	"slices"
)

// Graph reads the needs graph's two indexes: Needs is the forward index
// and NeededBy the reverse one. Task ids are global, so a chain crosses
// repos. An error is the store's read error and stops the walk.
type Graph interface {
	Needs(id string) ([]string, error)
	NeededBy(id string) ([]string, error)
}

// Link is the edge "Task needs Needs".
type Link struct {
	Task  string
	Needs string
}

// Hop is one task in a chain, Depth needs edges from the chain's root
// along the shortest path.
type Hop struct {
	ID    string
	Depth int
}

// CheckLink reports whether l may be added: a *RefusalError with
// CodeCycle when l.Needs already reaches l.Task, or is l.Task. The caller
// runs it and inserts the edge in one write transaction, so two reciprocal
// links never both pass.
func CheckLink(g Graph, l Link) error {
	if l.Task == "" || l.Needs == "" {
		return fmt.Errorf("%w: link %q needs %q", ErrBadCall, l.Task, l.Needs)
	}
	if l.Task == l.Needs {
		return &RefusalError{Code: CodeCycle}
	}
	found := false
	_, err := walk(l.Needs, g.Needs, func(id string) bool {
		found = id == l.Task
		return found
	})
	if err != nil {
		return err
	}
	if found {
		return &RefusalError{Code: CodeCycle}
	}
	return nil
}

// Chain returns what id needs and what needs it, transitively, each task
// once at its shortest depth, ordered by depth, then id length, then id:
// numeric order for T<n> ids. id itself is never in either list.
func Chain(g Graph, id string) (needs, neededBy []Hop, err error) {
	if id == "" {
		return nil, nil, fmt.Errorf("%w: chain of no task", ErrBadCall)
	}
	never := func(string) bool { return false }
	if needs, err = walk(id, g.Needs, never); err != nil {
		return nil, nil, err
	}
	if neededBy, err = walk(id, g.NeededBy, never); err != nil {
		return nil, nil, err
	}
	return needs, neededBy, nil
}

// walk visits every task reachable from root through next, breadth first,
// until stop answers true, and returns the visited tasks in Chain's order.
// The visited set keeps it finite on any finite graph, cycles included.
func walk(root string, next func(string) ([]string, error), stop func(string) bool) ([]Hop, error) {
	w := walker{next: next, stop: stop, seen: map[string]bool{root: true}}
	level := []string{root}
	for depth := 1; len(level) > 0 && !w.stopped; depth++ {
		var err error
		if level, err = w.expand(level, depth); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(w.hops, func(x, y Hop) int {
		return cmp.Or(cmp.Compare(x.Depth, y.Depth), cmp.Compare(len(x.ID), len(y.ID)), cmp.Compare(x.ID, y.ID))
	})
	return w.hops, nil
}

type walker struct {
	next    func(string) ([]string, error)
	stop    func(string) bool
	seen    map[string]bool
	hops    []Hop
	stopped bool
}

// expand visits the unseen tasks one link below level, at depth, and
// returns them as the next level.
func (w *walker) expand(level []string, depth int) ([]string, error) {
	var below []string
	for _, id := range level {
		ids, err := w.next(id)
		if err != nil {
			return nil, fmt.Errorf("rule: reading the links of %s: %w", id, err)
		}
		for _, n := range ids {
			if w.seen[n] {
				continue
			}
			w.seen[n] = true
			w.hops = append(w.hops, Hop{ID: n, Depth: depth})
			if w.stop(n) {
				w.stopped = true
				return nil, nil
			}
			below = append(below, n)
		}
	}
	return below, nil
}
