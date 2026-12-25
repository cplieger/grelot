//go:build linux

package talk

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
)

// State is how far a task is. Whether an open one can be worked on, and by
// whom, is worked out when somebody asks.
type State string

// The four states.
const (
	stateDraft   State = "draft" // an idea, not work yet
	stateOpen    State = "open"
	stateDone    State = "done"
	stateDropped State = "dropped"
)

// Values lists the states.
func (State) Values() []string {
	return []string{string(stateDraft), string(stateOpen), string(stateDone), string(stateDropped)}
}

const (
	// person owns what waits for the person: a task that is theirs waits for them.
	person = "user"

	maxTaskText = 16 << 10
	maxNote     = 500
	maxNeeds    = 32
	maxTasks    = 5000
	// maxClosed is how many closed tasks one list shows.
	maxClosed = 100
)

// task is one task as stored. Tasks outlive agents and every update.
type task struct {
	Path    string    `json:"path"`
	Title   string    `json:"title"`
	Text    string    `json:"text,omitempty"`
	State   State     `json:"state"`
	Note    string    `json:"note,omitempty"` // said at the end
	Needs   []uint64  `json:"needs,omitempty"`
	Opener  party     `json:"opener"`
	Owner   party     `json:"owner,omitzero"`
	Last    party     `json:"last,omitzero"`  // who had it before nobody did, until when
	Ended   party     `json:"ended,omitzero"` // who closed it
	Changed time.Time `json:"changed"`
	Again   time.Time `json:"again,omitzero"` // of a draft: look at it again
	Post    uint64    `json:"post,omitempty"` // the message its conversation stands under
}

// party is an agent as a task remembers it. After a restore a number can
// belong to somebody else: that agent is younger than At.
type party struct {
	Agent uint64    `json:"agent,omitempty"` // 0 for the person
	Name  string    `json:"name"`
	At    time.Time `json:"at"`
}

func (p party) user() bool { return p.Agent == 0 && p.Name == person }

var (
	tasks   = bolttable.Must(bolttable.DefineTable(kept, "tasks", bolttable.Uint64Key{}, bolttable.JSON[task](), bolttable.TableOptions{ID: "grelot.tasks"}))
	byOwner = bolttable.Must(bolttable.DefineIndex(tasks, "owner", bolttable.IndexOptions{}, func(id uint64, t *task) ([]bolttable.Entry, error) {
		if t.Owner.Agent == 0 {
			return nil, nil
		}
		return one(pair(t.Owner.Agent, id)), nil
	}))
)

// Task is a task as others see it.
type Task struct {
	ID     uint64
	Path   string
	Title  string
	Text   string
	State  State
	Note   string
	Opener string
	Opened time.Time
	Owner  string // "" for nobody, "user" for the person
	Since  time.Time
	Last   string // who had it, when nobody has it now
	Until  time.Time
	Ended  string // who closed it
	Closed time.Time
	Again  time.Time
	Ready  bool     // open, nobody's, and nothing it needs is missing
	Waits  []uint64 // what it needs that is not done
	Holds  int      // how many tasks wait for it, directly or through others
	Post   uint64
	// Of one task alone: the chains in both directions.
	Needs, NeededBy []Link
}

// Link is a task in a chain, Depth steps away.
type Link struct {
	ID    uint64
	Title string
	State State
	Owner string
	Depth int
}

// board is every task at one moment, with who needs whom.
type board struct {
	reader
	now    time.Time
	all    map[uint64]*task
	needed map[uint64][]uint64
}

// fewTasks is a board that only knows the tasks somebody puts on it.
func fewTasks(r *bolttable.ReadTx, now time.Time) *board {
	return &board{reader: reader{r, 0, map[uint64]agent{}}, now: now, all: map[uint64]*task{}, needed: map[uint64][]uint64{}}
}

func readBoard(r *bolttable.ReadTx, now time.Time) (*board, error) {
	b := fewTasks(r, now)
	err := tasks.Scan(r, bolttable.Range{}, func(id uint64, t *task) (bool, error) {
		row := *t
		b.all[id] = &row
		for _, n := range t.Needs {
			b.needed[n] = append(b.needed[n], id)
		}
		return true, nil
	})
	return b, err
}

// known is the agent p means, false when it is gone.
func (b *board) known(p party) (agent, bool, error) {
	if p.Agent == 0 {
		return agent{}, false, nil
	}
	a, err := b.agent(p.Agent)
	return a, err == nil && a.Name != "" && a.here(b.now) && !a.Since.After(p.At), err
}

// owner is the name of who owns t now: an agent whose name fell asleep since
// it took t owns it no more.
func (b *board) owner(t *task) (string, error) {
	if t.Owner.user() {
		return person, nil
	}
	a, known, err := b.known(t.Owner)
	if err != nil || !known || !a.awake(b.now) || a.Woke.After(t.Owner.At) {
		return "", err
	}
	return a.Name, nil
}

// called is p's name now.
func (b *board) called(p party) (string, error) {
	a, known, err := b.known(p)
	if known {
		return a.Name, err
	}
	return p.Name, err
}

func (b *board) waits(t *task) []uint64 {
	var out []uint64
	for _, n := range t.Needs {
		if need := b.all[n]; need == nil || need.State != stateDone {
			out = append(out, n)
		}
	}
	return out
}

// chain runs fn for every task that next leads to from id, each once, the
// near ones first.
func (b *board) chain(id uint64, next func(uint64) []uint64, fn func(id uint64, depth int)) {
	seen, row := map[uint64]bool{id: true}, []uint64{id}
	for depth := 1; len(row) > 0; depth++ {
		var after []uint64
		for _, from := range row {
			for _, to := range next(from) {
				if !seen[to] && b.all[to] != nil {
					seen[to] = true
					fn(to, depth)
					after = append(after, to)
				}
			}
		}
		row = after
	}
}

func (b *board) needs(id uint64) []uint64    { return b.all[id].Needs }
func (b *board) neededBy(id uint64) []uint64 { return b.needed[id] }

func (t *task) closed() bool { return t.State == stateDone || t.State == stateDropped }

func (b *board) view(id uint64) (Task, error) {
	t := b.all[id]
	out := Task{
		ID: id, Path: t.Path, Title: t.Title, Text: t.Text, State: t.State, Note: t.Note, Opened: t.Opener.At, Again: t.Again,
		Waits: b.waits(t), Post: t.Post, Closed: t.Ended.At,
	}
	var last party
	var failed error
	out.Owner, failed = b.owner(t)
	switch {
	case out.Owner != "":
		out.Since = t.Owner.At
	case t.Owner.Name != "": // asleep, and not tidied yet
		last, failed = b.past(t.Owner)
	default:
		last = t.Last
	}
	out.Until = last.At
	for _, n := range []struct {
		who party
		to  *string
	}{{t.Opener, &out.Opener}, {last, &out.Last}, {t.Ended, &out.Ended}} {
		name, err := b.called(n.who)
		*n.to, failed = name, cmpErr(failed, err)
	}
	out.Ready = t.State == stateOpen && out.Owner == "" && len(out.Waits) == 0
	if !t.closed() {
		b.chain(id, b.neededBy, func(n uint64, _ int) {
			if !b.all[n].closed() {
				out.Holds++
			}
		})
	}
	return out, failed
}

// past is the owner p as one that was: until its name fell asleep, else until
// now.
func (b *board) past(p party) (party, error) {
	a, known, err := b.known(p)
	p.At = b.now
	if known {
		p.Name = a.Name
		if !a.awake(b.now) {
			p.At = a.Until
		}
	}
	return p, err
}

func (b *board) links(id uint64, next func(uint64) []uint64) ([]Link, error) {
	var out []Link
	var failed error
	b.chain(id, next, func(n uint64, depth int) {
		t := b.all[n]
		owner, err := b.owner(t)
		failed = cmpErr(failed, err)
		out = append(out, Link{ID: n, Title: t.Title, State: t.State, Owner: owner, Depth: depth})
	})
	return out, failed
}

// people are whom a word about task id is for: its owner, or who opened it
// while nobody owns it, and who follows it.
func (b *board) people(id uint64) ([]uint64, error) {
	t := b.all[id]
	to, failed := b.following(func(a *agent) bool { return slices.Contains(a.Tasks, id) })
	owner, err := b.owner(t)
	failed = cmpErr(failed, err)
	who := t.Opener
	if owner != "" {
		who = t.Owner
	}
	more, err := b.reach(who)
	return append(to, more...), cmpErr(failed, err)
}

// reach is the number of p while that agent has a box, else nothing.
func (b *board) reach(p party) ([]uint64, error) {
	_, known, err := b.known(p)
	if !known {
		return nil, err
	}
	return []uint64{p.Agent}, err
}

// following lists the agents fn picks among those that have a box.
func (b *board) following(fn func(*agent) bool) ([]uint64, error) {
	var out []uint64
	err := agents.Scan(b.r, bolttable.Range{}, func(id uint64, a *agent) (bool, error) {
		if a.here(b.now) && fn(a) {
			out = append(out, id)
		}
		return true, nil
	})
	return out, err
}

// TaskQuery picks tasks; an empty part asks for nothing. Without Closed the
// open ones and the drafts are listed.
type TaskQuery struct {
	Path                  string // there or below
	Of                    string // a name, or "user": owned by them
	Ready, Drafts, Closed bool
}

// TaskList is a list of tasks with how many there are at its path.
type TaskList struct {
	Tasks               []Task
	Open, Ready, Drafts int
}

// Tasks lists tasks by number, closed ones the last closed first; those of
// one owner by how much waits for them.
func (t *Talk) Tasks(ctx context.Context, s Speaker, q *TaskQuery) (TaskList, error) {
	out := TaskList{Tasks: []Task{}}
	err := t.reading(ctx, s, func(r *bolttable.ReadTx, _ uint64) error {
		b, err := readBoard(r, time.Now())
		if err != nil {
			return err
		}
		return b.list(q, &out)
	})
	return out, err
}

func (b *board) list(q *TaskQuery, out *TaskList) error {
	for _, id := range slices.Sorted(maps.Keys(b.all)) {
		if q.Path != "" && !under(b.all[id].Path, q.Path) {
			continue
		}
		t, err := b.view(id)
		if err != nil {
			return err
		}
		switch t.State {
		case stateOpen:
			out.Open++
			if t.Ready {
				out.Ready++
			}
		case stateDraft:
			out.Drafts++
		}
		if q.picks(&t) {
			t.Text = ""
			out.Tasks = append(out.Tasks, t)
		}
	}
	switch {
	case q.Closed:
		slices.SortStableFunc(out.Tasks, func(a, b Task) int { return b.Closed.Compare(a.Closed) })
		out.Tasks = out.Tasks[:min(len(out.Tasks), maxClosed)]
	case q.Of != "":
		slices.SortStableFunc(out.Tasks, func(a, b Task) int { return cmp.Compare(b.Holds, a.Holds) })
	}
	return nil
}

func (q *TaskQuery) picks(t *Task) bool {
	closed := t.State == stateDone || t.State == stateDropped
	return closed == q.Closed && (!q.Ready || t.Ready) && (!q.Drafts || t.State == stateDraft) && (q.Of == "" || t.Owner == q.Of || closed && t.Ended == q.Of)
}

// Task answers one task with the chains of what it needs and what needs it.
func (t *Talk) Task(ctx context.Context, s Speaker, id uint64) (Task, error) {
	var out Task
	err := t.reading(ctx, s, func(r *bolttable.ReadTx, _ uint64) error {
		b, err := readBoard(r, time.Now())
		if err != nil {
			return err
		}
		row, err := b.get(id)
		if err != nil {
			return err
		}
		out, err = b.view(id)
		var there bool
		var errs [3]error
		out.Needs, errs[0] = b.links(id, b.needs)
		out.NeededBy, errs[1] = b.links(id, b.neededBy)
		if _, there, errs[2] = rootOf(r, id, row); !there {
			out.Post = 0
		}
		return cmpErr(err, errs[0], errs[1], errs[2])
	})
	return out, err
}

// Work is what an agent should know of the tasks when it starts: its own,
// how many are ready where it works, and how many drafts there are to be
// looked at again.
type Work struct {
	Mine         []Task
	Ready, Again int
}

// Work sums up the tasks for the speaker.
func (t *Talk) Work(ctx context.Context, s Speaker) (Work, error) {
	var out Work
	err := t.DB.View(ctx, func(r *bolttable.ReadTx) error {
		_, me, err := self(r, s)
		if err != nil {
			return err
		}
		b, err := readBoard(r, time.Now())
		if err != nil {
			return err
		}
		for _, id := range slices.Sorted(maps.Keys(b.all)) {
			t, err := b.view(id)
			if err != nil {
				return err
			}
			here := slices.ContainsFunc(me.Paths, func(p string) bool { return under(t.Path, p) })
			switch {
			case t.State == stateOpen && t.Owner == me.Name:
				t.Text = ""
				out.Mine = append(out.Mine, t)
			case t.Ready && here:
				out.Ready++
			case t.State == stateDraft && here && !t.Again.IsZero() && !t.Again.After(b.now):
				out.Again++
			}
		}
		return nil
	})
	return out, err
}

// owned lists the open tasks agent id owns by their numbers.
func owned(r *bolttable.ReadTx, id uint64) ([]string, error) {
	var list []string
	b := fewTasks(r, time.Now())
	err := byOwner.Scan(r, bolttable.Range{Prefix: ordkey.AppendUint64(nil, id)}, func(h bolttable.IndexHit[uint64]) (bool, error) {
		t, found, err := byOwner.Row(r, h)
		if err != nil || !found {
			return err == nil, err
		}
		owner, err := b.owner(&t)
		if owner != "" {
			list = append(list, fmt.Sprintf("T%d", h.RowKey))
		}
		return err == nil, err
	})
	return list, err
}
