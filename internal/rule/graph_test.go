package rule

import (
	"errors"
	"slices"
	"testing"
)

// memGraph is a needs graph held as its forward index.
type memGraph map[string][]string

var _ Graph = memGraph(nil)

func (g memGraph) Needs(id string) ([]string, error) { return g[id], nil }

func (g memGraph) NeededBy(id string) ([]string, error) {
	var by []string
	for task, needs := range g {
		if slices.Contains(needs, id) {
			by = append(by, task)
		}
	}
	slices.Sort(by)
	return by, nil
}

// failGraph fails every read of id.
type failGraph struct {
	memGraph
	id string
}

var errRead = errors.New("read failed")

func (g failGraph) Needs(id string) ([]string, error) {
	if id == g.id {
		return nil, errRead
	}
	return g.memGraph.Needs(id)
}

func (g failGraph) NeededBy(id string) ([]string, error) {
	if id == g.id {
		return nil, errRead
	}
	return g.memGraph.NeededBy(id)
}

// waves is design section 3.9's example: T4 needs T1, T5 needs T4, and T6
// needs T2 and T3, across two repos' ids.
func waves() memGraph {
	return memGraph{"T4": {"T1"}, "T5": {"T4"}, "T6": {"T2", "T3"}}
}

// shapes holds every shape of section 3.4: a series T3 needs T2 needs T1,
// a fan-out (T40 and T41 need T32) and a fan-in (T50 needs T40 and T41).
func shapes() memGraph {
	return memGraph{
		"T2": {"T1"}, "T3": {"T2"},
		"T40": {"T32"}, "T41": {"T32"}, "T50": {"T40", "T41"},
	}
}

func TestCheckLink(t *testing.T) {
	for _, tc := range []struct {
		name  string
		g     memGraph
		link  Link
		cycle bool
	}{
		{name: "a cycle refused, two tasks", g: memGraph{"T40": {"T32"}}, link: Link{Task: "T32", Needs: "T40"}, cycle: true},
		{name: "a cycle refused, through a series", g: waves(), link: Link{Task: "T1", Needs: "T5"}, cycle: true},
		{name: "a cycle refused, through a fan-in", g: shapes(), link: Link{Task: "T32", Needs: "T50"}, cycle: true},
		{name: "a cycle refused, one side of a fan-out", g: shapes(), link: Link{Task: "T32", Needs: "T41"}, cycle: true},
		{name: "a task needing itself", g: memGraph{}, link: Link{Task: "T1", Needs: "T1"}, cycle: true},
		{name: "a task needing itself with other links", g: waves(), link: Link{Task: "T4", Needs: "T4"}, cycle: true},
		{name: "a series extended", g: waves(), link: Link{Task: "T7", Needs: "T5"}},
		{name: "a parallel task linked", g: waves(), link: Link{Task: "T6", Needs: "T1"}},
		{name: "a fan-out widened", g: shapes(), link: Link{Task: "T42", Needs: "T32"}},
		{name: "a redundant link across a fan-in", g: shapes(), link: Link{Task: "T50", Needs: "T32"}},
		{name: "two fan-out sides joined", g: shapes(), link: Link{Task: "T41", Needs: "T40"}},
		{name: "an existing link again", g: waves(), link: Link{Task: "T5", Needs: "T4"}},
		{name: "unknown tasks", g: memGraph{}, link: Link{Task: "T8", Needs: "T9"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckLink(tc.g, tc.link)
			if !tc.cycle {
				if err != nil {
					t.Errorf("CheckLink(%+v) = %v; want nil", tc.link, err)
				}
				return
			}
			var r *RefusalError
			if !errors.As(err, &r) || r.Code != CodeCycle {
				t.Errorf("CheckLink(%+v) = %v; want code cycle", tc.link, err)
			}
		})
	}
}

func TestCheckLink_badCall(t *testing.T) {
	for _, l := range []Link{{Needs: "T1"}, {Task: "T1"}, {}} {
		if err := CheckLink(memGraph{}, l); !errors.Is(err, ErrBadCall) {
			t.Errorf("CheckLink(%+v) = %v; want ErrBadCall", l, err)
		}
	}
}

func TestCheckLink_readError(t *testing.T) {
	g := failGraph{memGraph: waves(), id: "T4"}
	if err := CheckLink(g, Link{Task: "T1", Needs: "T5"}); !errors.Is(err, errRead) {
		t.Errorf("CheckLink = %v; want the read error", err)
	}
}

func TestChain(t *testing.T) {
	for _, tc := range []struct {
		name     string
		g        memGraph
		id       string
		needs    []Hop
		neededBy []Hop
	}{
		{name: "the middle of a series", g: waves(), id: "T4", needs: []Hop{{"T1", 1}}, neededBy: []Hop{{"T5", 1}}},
		{name: "the end of a series", g: waves(), id: "T5", needs: []Hop{{"T4", 1}, {"T1", 2}}},
		{name: "the start of a series", g: waves(), id: "T1", neededBy: []Hop{{"T4", 1}, {"T5", 2}}},
		{name: "a fan-in", g: waves(), id: "T6", needs: []Hop{{"T2", 1}, {"T3", 1}}},
		{
			name: "a fan-out once per task",
			g:    shapes(), id: "T32",
			neededBy: []Hop{{"T40", 1}, {"T41", 1}, {"T50", 2}},
		},
		{
			name: "the shortest depth of a redundant link",
			g:    memGraph{"T50": {"T40", "T32"}, "T40": {"T32"}}, id: "T50",
			needs: []Hop{{"T32", 1}, {"T40", 1}},
		},
		{name: "a task with no links", g: waves(), id: "T7"},
		{
			name: "ids at one depth in numeric order",
			g:    memGraph{"T1": {"T10", "T2", "T9"}, "T10": {"T100"}, "T2": {"T3"}}, id: "T1",
			needs: []Hop{{"T2", 1}, {"T9", 1}, {"T10", 1}, {"T3", 2}, {"T100", 2}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			needs, neededBy, err := Chain(tc.g, tc.id)
			if err != nil {
				t.Fatalf("Chain(%q) error = %v", tc.id, err)
			}
			if !slices.Equal(needs, tc.needs) {
				t.Errorf("Chain(%q) needs = %v; want %v", tc.id, needs, tc.needs)
			}
			if !slices.Equal(neededBy, tc.neededBy) {
				t.Errorf("Chain(%q) neededBy = %v; want %v", tc.id, neededBy, tc.neededBy)
			}
		})
	}
}

func TestChain_errors(t *testing.T) {
	if _, _, err := Chain(memGraph{}, ""); !errors.Is(err, ErrBadCall) {
		t.Errorf("Chain(\"\") = %v; want ErrBadCall", err)
	}
	for _, id := range []string{"T1", "T5"} {
		g := failGraph{memGraph: waves(), id: id}
		if _, _, err := Chain(g, "T4"); !errors.Is(err, errRead) {
			t.Errorf("Chain with %s failing = %v; want the read error", id, err)
		}
	}
}
