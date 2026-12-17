package store

import (
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
)

// Member reports whether a task at path naming the project named belongs
// to p: it names p, or names none and lies under one of p's paths.
func (p *Project) Member(path ids.WorkPath, named ids.Project) bool {
	if named != 0 {
		return named == p.ID
	}
	return p.depth(path) >= 0
}

// depth is the length of p's most specific path holding path, -1 for
// none.
func (p *Project) depth(path ids.WorkPath) int {
	d := -1
	for _, root := range p.Paths {
		if rule.Under(string(path), string(root)) {
			d = max(d, len(root))
		}
	}
	return d
}

// CountedIn is the project a task at path naming the project named
// counts in: the one it names, else the project of ps, which is sorted
// by id, whose path holding the task is the most specific, the older on
// a tie; 0 for none.
func CountedIn(path ids.WorkPath, named ids.Project, ps []Project) ids.Project {
	if named != 0 {
		return named
	}
	best, at := ids.Project(0), -1
	for i := range ps {
		if d := ps[i].depth(path); d > at {
			best, at = ps[i].ID, d
		}
	}
	return best
}
