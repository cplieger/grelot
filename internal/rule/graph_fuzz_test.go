package rule

import (
	"errors"
	"slices"
	"strconv"
	"testing"
)

// fuzzTasks reaches two-digit ids, so Chain's numeric order is exercised.
const fuzzTasks = 12

// distances is the all-pairs needs distance by Floyd-Warshall, 0 for no
// path, an oracle independent of the walk under test.
func distances(g memGraph) [fuzzTasks][fuzzTasks]int {
	var d [fuzzTasks][fuzzTasks]int
	for task, needs := range g {
		a, _ := strconv.Atoi(task[1:])
		for _, n := range needs {
			b, _ := strconv.Atoi(n[1:])
			d[a][b] = 1
		}
	}
	for k := range fuzzTasks {
		for i := range fuzzTasks {
			for j := range fuzzTasks {
				if d[i][k] == 0 || d[k][j] == 0 {
					continue
				}
				if via := d[i][k] + d[k][j]; d[i][j] == 0 || via < d[i][j] {
					d[i][j] = via
				}
			}
		}
	}
	return d
}

func fuzzID(i int) string { return "T" + strconv.Itoa(i) }

// FuzzCheckLink_noCycleAdmitted adds each byte pair's link that CheckLink
// admits: a link is refused exactly when it would close a cycle, the graph
// never holds one, and Chain matches the closure at its shortest depths.
func FuzzCheckLink_noCycleAdmitted(f *testing.F) {
	f.Add([]byte{1, 0, 2, 1, 0, 2})
	f.Add([]byte{0, 0})
	f.Add([]byte{4, 1, 5, 4, 1, 5, 6, 2, 6, 3, 3, 6})
	f.Add([]byte{40, 32, 41, 32, 50, 40, 50, 41, 32, 50})
	f.Add([]byte{0, 10, 0, 2, 0, 11, 2, 10})
	f.Fuzz(func(t *testing.T, pairs []byte) {
		g := memGraph{}
		for i := 0; i+1 < len(pairs); i += 2 {
			a, b := int(pairs[i])%fuzzTasks, int(pairs[i+1])%fuzzTasks
			closes := a == b || distances(g)[b][a] > 0
			err := CheckLink(g, Link{Task: fuzzID(a), Needs: fuzzID(b)})
			var r *RefusalError
			switch {
			case closes && (!errors.As(err, &r) || r.Code != CodeCycle):
				t.Fatalf("T%d needs T%d closes a cycle in %v: err = %v", a, b, g, err)
			case !closes && err != nil:
				t.Fatalf("T%d needs T%d refused in %v: %v", a, b, g, err)
			case !closes && !slices.Contains(g[fuzzID(a)], fuzzID(b)):
				g[fuzzID(a)] = append(g[fuzzID(a)], fuzzID(b))
			}
		}
		d := distances(g)
		for i := range fuzzTasks {
			if d[i][i] != 0 {
				t.Fatalf("a cycle through T%d was admitted: %v", i, g)
			}
			needs, neededBy, err := Chain(g, fuzzID(i))
			if err != nil {
				t.Fatalf("Chain(T%d) error = %v", i, err)
			}
			var wantNeeds, wantBy []Hop
			for j := range fuzzTasks {
				if d[i][j] > 0 {
					wantNeeds = append(wantNeeds, Hop{ID: fuzzID(j), Depth: d[i][j]})
				}
				if d[j][i] > 0 {
					wantBy = append(wantBy, Hop{ID: fuzzID(j), Depth: d[j][i]})
				}
			}
			byDepth := func(x, y Hop) int { return x.Depth - y.Depth }
			slices.SortStableFunc(wantNeeds, byDepth)
			slices.SortStableFunc(wantBy, byDepth)
			if !slices.Equal(needs, wantNeeds) || !slices.Equal(neededBy, wantBy) {
				t.Fatalf("Chain(T%d) = %v, %v; want %v, %v in %v", i, needs, neededBy, wantNeeds, wantBy, g)
			}
		}
	})
}
