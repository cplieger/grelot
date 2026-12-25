//go:build linux

package serve

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/cplieger/go/api"
	"github.com/cplieger/grelot/internal/talk"
)

var taskTaken = api.Code{Name: talk.TaskTaken, Status: http.StatusConflict, About: "Another agent owns this task, or the person does."}

// TaskInfo is a task as everybody sees it.
//
//deadset:ignore DS1501 -- the API's description names it
type TaskInfo struct {
	// Its number; people and agents write it as T31.
	ID    int    `json:"id"`
	Path  string `json:"path"`
	Title string `json:"title"`
	// Left out in lists.
	Text  string     `json:"text,omitempty"`
	State talk.State `json:"state"`
	// What was said when it was closed.
	Note     string    `json:"note,omitempty"`
	OpenedBy string    `json:"opened_by"`
	Opened   time.Time `json:"opened"`
	// The name of the agent that owns it, or user for the person; left out
	// while nobody does.
	Owner string     `json:"owner,omitempty"`
	Since *time.Time `json:"since,omitempty"`
	// Who had it last, and until when, while nobody owns it.
	LastOwner string     `json:"last_owner,omitempty"`
	Until     *time.Time `json:"until,omitempty"`
	ClosedBy  string     `json:"closed_by,omitempty"`
	Closed    *time.Time `json:"closed,omitempty"`
	// When a draft is to be looked at again.
	Again *time.Time `json:"again,omitempty"`
	// Open, nobody's, and everything it needs is done.
	Ready bool `json:"ready"`
	// The tasks it needs that are not done.
	WaitsFor []int `json:"waits_for"`
	// How many tasks wait for it, directly or through others.
	HoldsUp int `json:"holds_up"`
	// The message its conversation stands under; left out when that has ended.
	Message int `json:"message,omitempty"`
}

// TaskLink is a task in a chain.
//
//deadset:ignore DS1501 -- the API's description names it
type TaskLink struct {
	ID    int        `json:"id"`
	Title string     `json:"title"`
	State talk.State `json:"state"`
	Owner string     `json:"owner,omitempty"`
	// How many steps away it is.
	Depth int `json:"depth"`
}

func when(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func ints(l []uint64) []int {
	out := make([]int, len(l))
	for i, n := range l {
		out[i] = asInt(n)
	}
	return out
}

func numbers(l []int) []uint64 {
	out := make([]uint64, len(l))
	for i, n := range l {
		out[i] = number(n)
	}
	return out
}

func taskInfo(t *talk.Task) TaskInfo {
	return TaskInfo{
		ID: asInt(t.ID), Path: t.Path, Title: t.Title, Text: t.Text, State: t.State, Note: t.Note, OpenedBy: t.Opener, Opened: t.Opened,
		Owner: t.Owner, Since: when(t.Since), LastOwner: t.Last, Until: when(t.Until), ClosedBy: t.Ended, Closed: when(t.Closed),
		Again: when(t.Again), Ready: t.Ready, WaitsFor: ints(t.Waits), HoldsUp: t.Holds, Message: asInt(t.Post),
	}
}

func taskInfos(l []talk.Task) []TaskInfo {
	out := make([]TaskInfo, len(l))
	for i := range l {
		out[i] = taskInfo(&l[i])
	}
	return out
}

func taskLinks(l []talk.Link) []TaskLink {
	out := make([]TaskLink, len(l))
	for i, n := range l {
		out[i] = TaskLink{ID: asInt(n.ID), Title: n.Title, State: n.State, Owner: n.Owner, Depth: n.Depth}
	}
	return out
}

// TaskNew is a task to open, or an idea to keep as a draft.
//
//deadset:ignore DS1501 -- the API's description names it
type TaskNew struct {
	Path  string `json:"path" min:"1" max:"1024"`
	Title string `json:"title" min:"1" max:"120"`
	Text  string `json:"text,omitempty" max:"16384"`
	// The tasks that must be done first.
	Needs []int `json:"needs,omitempty" max:"32"`
	// Who owns it at once: the name of an agent, one's own too, or user for the
	// person.
	For string `json:"for,omitempty" max:"48"`
	// An idea, not work yet: nobody owns it and nobody is woken.
	Draft bool `json:"draft,omitempty"`
	// Of a draft: when to look at it again.
	Again *time.Time `json:"again,omitempty"`
}

// TaskEdit changes a task; what is left out stays.
//
//deadset:ignore DS1501 -- the API's description names it
type TaskEdit struct {
	Title *string `json:"title,omitempty" max:"120"`
	Text  *string `json:"text,omitempty" max:"16384"`
	// All it needs from now on.
	Needs *[]int `json:"needs,omitempty"`
	// Of a draft: when to look at it again.
	Again *time.Time `json:"again,omitempty"`
	// Makes a draft real.
	Open bool `json:"open,omitempty"`
}

// TaskPlace says where to look for a ready task.
//
//deadset:ignore DS1501 -- the API's description names it
type TaskPlace struct {
	// There or below; everywhere when it is left out.
	Path string `json:"path,omitempty" max:"1024"`
}

// TaskHand names who gets a task.
//
//deadset:ignore DS1501 -- the API's description names it
type TaskHand struct {
	// The name of an agent, or user for the person.
	To string `json:"to" min:"2" max:"48"`
}

// TaskEnd closes a task.
//
//deadset:ignore DS1501 -- the API's description names it
type TaskEnd struct {
	// It will not be done; what needs it goes on waiting.
	Dropped bool   `json:"dropped,omitempty"`
	Note    string `json:"note,omitempty" max:"500"`
}

// TaskDone is a task after a change, with whom that wakes.
//
//deadset:ignore DS1501 -- the API's description names it
type TaskDone struct {
	You   You       `json:"you"`
	Task  TaskInfo  `json:"task"`
	Woken []Reached `json:"woken"`
	Notes []string  `json:"notes"`
}

// TaskWhole is one task with its chains.
//
//deadset:ignore DS1501 -- the API's description names it
type TaskWhole struct {
	You  You      `json:"you"`
	Task TaskInfo `json:"task"`
	// What it needs, the near ones first.
	Needs []TaskLink `json:"needs"`
	// What needs it, the near ones first.
	NeededBy []TaskLink `json:"needed_by"`
}

// TaskList is a list of tasks, with how many there are in all at its path.
//
//deadset:ignore DS1501 -- the API's description names it
type TaskList struct {
	You    You        `json:"you"`
	Tasks  []TaskInfo `json:"tasks"`
	Open   int        `json:"open"`
	Ready  int        `json:"ready"`
	Drafts int        `json:"drafts"`
}

// WorkInfo is what an agent should know of the tasks when it starts.
//
//deadset:ignore DS1501 -- the API's description names it
type WorkInfo struct {
	Mine []TaskInfo `json:"mine"`
	// How many are ready where it works.
	Ready int `json:"ready"`
	// How many drafts there are to be looked at again.
	Again int `json:"again"`
}

type (
	taskOpening struct {
		asAgent
		Repeat api.Once
		Body   TaskNew
	}
	taskEditing struct {
		asAgent
		Repeat api.Once
		ID     int `path:"id" min:"1"`
		Body   TaskEdit
	}
	oneTask struct {
		asAgent
		ID int `path:"id" min:"1"`
	}
	taskClaim struct {
		asAgent
		Repeat api.Once
		ID     int `path:"id" min:"1"`
	}
	taskNext struct {
		asAgent
		Repeat api.Once
		Body   TaskPlace
	}
	taskGiving struct {
		asAgent
		Repeat api.Once
		ID     int `path:"id" min:"1"`
		Body   TaskHand
	}
	taskEnding struct {
		asAgent
		Repeat api.Once
		ID     int `path:"id" min:"1"`
		Body   TaskEnd
	}
	taskListing struct {
		asAgent
		// There or below.
		Path string `query:"path,optional" max:"1024"`
		// Owned by this agent, or by the person: user. Those that hold up the
		// most come first.
		Of string `query:"of,optional" max:"48"`
		// Only what can be taken now.
		Ready bool `query:"ready,optional"`
		// Only drafts.
		Drafts bool `query:"drafts,optional"`
		// The last hundred that were closed, in place of the open ones.
		Closed bool `query:"closed,optional"`
	}
	taskReplying struct {
		asAgent
		Repeat api.Once
		ID     int `path:"id" min:"1"`
		Body   TaskWord
	}
)

// TaskWord is a message about a task.
//
//deadset:ignore DS1501 -- the API's description names it
type TaskWord struct {
	Text string `json:"text" min:"1" max:"65536"`
}

func (s *Server) taskDone(ctx context.Context, by talk.Speaker, t *talk.Task, sent *talk.Sent, err error, texts ...string) (TaskDone, error) {
	if err != nil {
		return TaskDone{}, err
	}
	out := TaskDone{Task: taskInfo(t), Woken: s.reached(sent), Notes: some(sent.Notes)}
	for _, text := range texts {
		if rule, ok := looksSecret(text); ok {
			out.Notes = append(out.Notes, fmt.Sprintf("this looks as if it held a secret (%s): if it does, put another text in its place now with grelot task change T%d, run grelot retract %d, and have the secret changed", rule, t.ID, t.Post))
			break
		}
	}
	if out.You, err = s.you(ctx, by); err != nil {
		// It is saved, whatever happened to the session since.
		out.You = You{Name: sent.Me.Name, Until: sent.Me.Until}
	}
	return out, nil
}

func (s *Server) taskOpen(ctx context.Context, in taskOpening) (TaskDone, error) {
	b, by := &in.Body, in.speaker(ctx)
	n := talk.NewTask{Path: b.Path, Title: b.Title, Text: b.Text, Draft: b.Draft, Needs: numbers(b.Needs), For: b.For}
	if b.Again != nil {
		n.Again = *b.Again
	}
	t, sent, err := s.Talk.OpenTask(ctx, by, &n)
	return s.taskDone(ctx, by, &t, &sent, err, n.Title, n.Text)
}

func (s *Server) taskChange(ctx context.Context, in taskEditing) (TaskDone, error) {
	b, by := &in.Body, in.speaker(ctx)
	c := talk.TaskChange{Title: b.Title, Text: b.Text, Again: b.Again, Open: b.Open}
	if b.Needs != nil {
		n := numbers(*b.Needs)
		c.Needs = &n
	}
	t, sent, err := s.Talk.ChangeTask(ctx, by, number(in.ID), &c)
	var texts []string
	for _, part := range []*string{b.Title, b.Text} {
		if part != nil {
			texts = append(texts, *part)
		}
	}
	return s.taskDone(ctx, by, &t, &sent, err, texts...)
}

func (s *Server) taskTake(ctx context.Context, in taskClaim) (TaskDone, error) {
	by := in.speaker(ctx)
	t, sent, err := s.Talk.Take(ctx, by, number(in.ID), "")
	return s.taskDone(ctx, by, &t, &sent, err)
}

func (s *Server) taskTakeNext(ctx context.Context, in taskNext) (TaskDone, error) {
	by := in.speaker(ctx)
	t, sent, err := s.Talk.Take(ctx, by, 0, in.Body.Path)
	return s.taskDone(ctx, by, &t, &sent, err)
}

func (s *Server) taskGive(ctx context.Context, in taskGiving) (TaskDone, error) {
	by := in.speaker(ctx)
	t, sent, err := s.Talk.Give(ctx, by, number(in.ID), in.Body.To)
	return s.taskDone(ctx, by, &t, &sent, err)
}

func (s *Server) taskFree(ctx context.Context, in taskClaim) (TaskDone, error) {
	by := in.speaker(ctx)
	t, sent, err := s.Talk.FreeTask(ctx, by, number(in.ID))
	return s.taskDone(ctx, by, &t, &sent, err)
}

func (s *Server) taskEnd(ctx context.Context, in taskEnding) (TaskDone, error) {
	by := in.speaker(ctx)
	t, sent, err := s.Talk.EndTask(ctx, by, number(in.ID), in.Body.Dropped, in.Body.Note)
	return s.taskDone(ctx, by, &t, &sent, err)
}

func (s *Server) taskReply(ctx context.Context, in taskReplying) (Delivery, error) {
	return s.deliver(ctx, in.asAgent, nil, &talk.Draft{Task: number(in.ID), Body: in.Body.Text})
}

func (s *Server) task(ctx context.Context, in oneTask) (TaskWhole, error) {
	by := in.speaker(ctx)
	t, err := s.Talk.Task(ctx, by, number(in.ID))
	if err != nil {
		return TaskWhole{}, err
	}
	out := TaskWhole{Task: taskInfo(&t), Needs: taskLinks(t.Needs), NeededBy: taskLinks(t.NeededBy)}
	out.You, err = s.you(ctx, by)
	return out, err
}

func (s *Server) tasks(ctx context.Context, in taskListing) (TaskList, error) {
	by := in.speaker(ctx)
	l, err := s.Talk.Tasks(ctx, by, &talk.TaskQuery{Path: in.Path, Of: in.Of, Ready: in.Ready, Drafts: in.Drafts, Closed: in.Closed})
	if err != nil {
		return TaskList{}, err
	}
	out := TaskList{Tasks: taskInfos(l.Tasks), Open: l.Open, Ready: l.Ready, Drafts: l.Drafts}
	out.You, err = s.you(ctx, by)
	return out, err
}

// taskCalls are the calls about tasks, each made by call.
func (s *Server) taskCalls(call func(name, method, path, about string, h api.Handler, codes ...api.Code) api.Call) []api.Call {
	open := call("tasks.open", http.MethodPost, "/api/tasks", "Opens a task as a post on its path, which wakes who follows that, or keeps an idea as a draft, which wakes nobody.", api.Do(s.taskOpen), notFound, full, tooFast)
	open.Status = http.StatusCreated
	word := call("tasks.reply", http.MethodPost, "/api/tasks/{id}/replies", "Writes about a task. It wakes who owns it, or who opened it while nobody does, and who follows it.", api.Do(s.taskReply), notFound, full, tooFast)
	word.MaxBody, word.Status = maxSend, http.StatusCreated
	return []api.Call{
		call("tasks.list", http.MethodGet, "/api/tasks", "Lists the open tasks and the drafts, or the closed ones.", api.Do(s.tasks)),
		open,
		call("tasks.get", http.MethodGet, "/api/tasks/{id}", "Reads one task with the chains of what it needs and what needs it.", api.Do(s.task), notFound),
		call("tasks.change", http.MethodPut, "/api/tasks/{id}", "Changes a task, or makes a draft real, which wakes who follows its path.", api.Do(s.taskChange), notFound, tooLate),
		call("tasks.take", http.MethodPost, "/api/tasks/{id}/take", "Makes a task this agent's own, also one that still waits for others.", api.Do(s.taskTake), notFound, tooLate, taskTaken),
		call("tasks.take_next", http.MethodPost, "/api/tasks/take-next", "Takes the oldest task that is ready.", api.Do(s.taskTakeNext), notFound),
		call("tasks.give", http.MethodPost, "/api/tasks/{id}/give", "Gives a task to another agent, which wakes it, or to the person.", api.Do(s.taskGive), notFound, tooLate, notYours),
		call("tasks.free", http.MethodPost, "/api/tasks/{id}/free", "Gives a task back, so that others can take it.", api.Do(s.taskFree), notFound, tooLate, notYours),
		call("tasks.end", http.MethodPost, "/api/tasks/{id}/end", "Closes a task as done, or drops it, and tells whoever waited for it.", api.Do(s.taskEnd), notFound, tooLate),
		word,
	}
}
