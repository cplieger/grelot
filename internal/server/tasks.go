package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/secretwarn"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// StateFilter is a task list's state query: a stored state, or closed for
// done and dropped together.
type StateFilter string

// The states a task list filters by.
const (
	StateOpen    StateFilter = "open"
	StateDraft   StateFilter = "draft"
	StateDone    StateFilter = "done"
	StateDropped StateFilter = "dropped"
	StateClosed  StateFilter = "closed"
)

// Bytes is the lengths the server takes.
func (StateFilter) Bytes() (lo, hi int) { return 0, len(StateDropped) }

// Values lists every StateFilter, in the order the document does.
func (StateFilter) Values() []string {
	return []string{string(StateOpen), string(StateDraft), string(StateDone), string(StateDropped), string(StateClosed)}
}

// Known reports whether f is one of the filter's values.
func (f StateFilter) Known() bool {
	_, ok := f.states()
	return ok
}

// states answers the stored states f keeps, false for a value outside the
// filter's set.
func (f StateFilter) states() ([]rule.State, bool) {
	switch f {
	case StateOpen, StateDraft, StateDone, StateDropped:
		return []rule.State{rule.State(f)}, true
	case StateClosed:
		return []rule.State{rule.Done, rule.Dropped}, true
	}
	return nil, false
}

// TaskRow is a task as the wire shows it: its stored fields, the board
// column and readiness derived at read, and its owner under the current
// name. Tag is what If-Match takes.
type TaskRow struct {
	Created    time.Time    `json:"created"`
	Updated    time.Time    `json:"updated"`
	ReadySince *time.Time   `json:"ready_since,omitempty"`
	Closed     *time.Time   `json:"closed,omitempty"`
	Revisit    *time.Time   `json:"revisit,omitempty"`
	Due        *bool        `json:"due,omitempty"`
	Owner      *IdentityRef `json:"owner,omitempty"`
	// LastOwner, UnownedSince and UnownedReason are the owner the task
	// last lost, and when and why, until a take, a done or a drop.
	LastOwner     *PreviousHolder    `json:"last_owner,omitempty"`
	UnownedSince  *time.Time         `json:"unowned_since,omitempty"`
	UnownedReason *store.FreedReason `json:"unowned_reason,omitempty"`
	// Project is the project the task counts in: the one it names, else
	// the one whose path holding it is the most specific.
	Project *wire.ProjectID `json:"project,omitempty"`
	// SecretWarning names the rule only on the answer of the write whose
	// text matched, to its caller; every read carries the generic flag.
	SecretWarning *TaskSecretRow  `json:"secret_warning,omitempty"`
	Opened        *ids.MessageRef `json:"opened,omitempty"`
	State         rule.State      `json:"state"`
	Column        rule.Column     `json:"column"`
	Path          wire.WorkPath   `json:"path"`
	Title         string          `json:"title"`
	Body          string          `json:"body"`
	Note          string          `json:"note,omitempty"`
	Tag           string          `json:"tag"`
	// Dependants, UnblocksCount and HoldsBack are answered by a blocking
	// list alone.
	UnblocksCount *wire.Count    `json:"unblocks_count,omitempty"`
	HoldsBack     *wire.Count    `json:"holds_back,omitempty"`
	Refs          []string       `json:"refs"`
	Needs         []wire.TaskID  `json:"needs"`
	NeededBy      []wire.TaskID  `json:"needed_by"`
	Dependants    []DependantRow `json:"dependants,omitempty"`
	ID            wire.TaskID    `json:"id"`
	NeedsDone     bool           `json:"needs_done"`
	Current       bool           `json:"current"`
}

// TaskSecretRow is a task's secret warning: Rule on the matching write's
// answer, or Generic on every read, and the field that matched, the
// title's when both did.
type TaskSecretRow struct {
	Rule    *string     `json:"rule,omitempty"`
	Generic *bool       `json:"generic,omitempty"`
	Field   SecretField `json:"field"`
}

// SecretField names the task field a secret warning is about.
type SecretField string

// The task fields a secret warning names.
const (
	SecretFieldTitle SecretField = "title"
	secretFieldBody  SecretField = "body"
)

// Values lists every SecretField, in the order the document does.
func (SecretField) Values() []string {
	return []string{string(SecretFieldTitle), string(secretFieldBody)}
}

// TaskAnswer is one task's row and every live poll linked to it, newest
// first, read after the task.
type TaskAnswer struct {
	Polls []PollLinkRow `json:"polls"`
	TaskRow
}

// DependantRow is an open task or draft that directly needs a blocking
// list's task. Owner is null when it has none; Unblocks is true when the
// listed task is its only unfinished need.
type DependantRow struct {
	Owner    *IdentityRef `json:"owner"`
	Title    string       `json:"title"`
	Column   rule.Column  `json:"column"`
	ID       wire.TaskID  `json:"id"`
	Unblocks bool         `json:"unblocks"`
}

// Blocking is the blocking filter's value: a name with an optional
// leading @, or BlockingMe.
type Blocking string

// Bytes is the lengths the server takes.
func (Blocking) Bytes() (lo, hi int) { return 0, len("@") + wire.MaxHandleBytes }

// BlockingMe is the blocking filter's value for the caller's own
// identity, which a name never spells.
const BlockingMe Blocking = "@me"

// TaskCreateBody is a new task: open by default, or a draft, which alone
// takes Revisit and never Own.
type TaskCreateBody struct {
	Revisit *time.Time      `json:"revisit,omitempty"`
	Body    *wire.PostText  `json:"body,omitempty"`
	Project *wire.ProjectID `json:"project,omitempty"`
	State   *rule.State     `json:"state,omitempty"`
	Path    wire.WorkPath   `json:"path"`
	Title   wire.Title      `json:"title"`
	Own     bool            `json:"own,omitempty"`
}

// TaskUpdateBody carries only the fields to change: an omitted field is
// kept, and one Clear names is cleared; a field is never both sent and
// named in Clear. A field sent as null is refused as invalid_body, so
// only Clear clears one. State moves along the transition table, Owner
// assigns the task as take or give would, and Revisit applies to a draft
// only.
type TaskUpdateBody struct {
	Title   *wire.Title     `json:"title,omitempty"`
	Refs    *wire.Refs      `json:"refs,omitempty"`
	State   *rule.State     `json:"state,omitempty"`
	Owner   *wire.Name      `json:"owner,omitempty"`
	Revisit *time.Time      `json:"revisit,omitempty"`
	Body    *wire.PostText  `json:"body,omitempty"`
	Project *wire.ProjectID `json:"project,omitempty"`
	Clear   TaskFields      `json:"clear,omitempty"`
}

// TaskField names a task field an update clears.
type TaskField string

// The task fields an update clears.
const (
	TaskFieldRevisit TaskField = "revisit"
	TaskFieldBody    TaskField = "body"
	TaskFieldProject TaskField = "project"
)

// Values lists every TaskField, in the order the document does.
func (TaskField) Values() []string {
	return []string{string(TaskFieldRevisit), string(TaskFieldBody), string(TaskFieldProject)}
}

// TaskFields is the fields an update clears.
type TaskFields []TaskField

// Count is the lengths the server takes.
func (TaskFields) Count() (lo, hi int) { return 0, 3 }

// TaskParams names a task.
type TaskParams struct {
	ID wire.TaskID `json:"id"`
}

// TaskListQuery selects tasks. Without State it keeps open tasks and
// drafts; each column flag keeps that board column, several their union.
type TaskListQuery struct {
	Path     *wire.WorkPath  `json:"path,omitempty"`
	Project  *wire.ProjectID `json:"project,omitempty"`
	State    *StateFilter    `json:"state,omitempty"`
	Blocking *Blocking       `json:"blocking,omitempty"`
	StaleMS  *wire.StaleMS   `json:"stale_ms,omitempty"`
	Since    *time.Time      `json:"since,omitempty"`
	httpwire.Page
	Ready      bool `json:"ready,omitempty"`
	Unowned    bool `json:"unowned,omitempty"`
	Mine       bool `json:"mine,omitempty"`
	Waiting    bool `json:"waiting,omitempty"`
	Queued     bool `json:"queued,omitempty"`
	InProgress bool `json:"in_progress,omitempty"`
	Due        bool `json:"due,omitempty"`
}

// ScopeQuery names one path or one project.
type ScopeQuery struct {
	Path    *wire.WorkPath  `json:"path,omitempty"`
	Project *wire.ProjectID `json:"project,omitempty"`
}

// OverviewAnswer is a path's or project's work as the caller sees it:
// its own open tasks, the ready ones, what holds its waiting tasks back,
// and the drafts due for a look.
type OverviewAnswer struct {
	Mine     []TaskRow `json:"mine"`
	Ready    []TaskRow `json:"ready"`
	Blockers []TaskRow `json:"blockers"`
	Due      []TaskRow `json:"due"`
}

// TakeBody takes a task, and with Start makes it the caller's current one.
type TakeBody struct {
	Start bool `json:"start,omitempty"`
}

// GiveBody gives the caller's task to To.
type GiveBody struct {
	To wire.Name `json:"to"`
}

// LinkBody names the task a task needs.
type LinkBody struct {
	Needs wire.TaskID `json:"needs"`
}

// CloseBody completes or drops a task with an optional Note.
type CloseBody struct {
	Note wire.Note `json:"note,omitempty"`
}

// OpenBody promotes a draft, owned by the caller with Own.
type OpenBody struct {
	Own bool `json:"own,omitempty"`
}

// TakeNextBody names the one path or project take-next takes from.
type TakeNextBody struct {
	Path    *wire.WorkPath  `json:"path,omitempty"`
	Project *wire.ProjectID `json:"project,omitempty"`
	Start   bool            `json:"start,omitempty"`
}

// overviewLimit is the rows one page of an overview group reads.
const overviewLimit = 50

func ruleCodes(cs ...rule.Code) []errcode.Code {
	out := make([]errcode.Code, len(cs))
	for i, c := range cs {
		out[i] = errcode.Code(c)
	}
	return out
}

func taskRows() []httpwire.Endpoint {
	owners := []*httpwire.Owner{store.RowOwner}
	row := reflect.TypeFor[TaskRow]()
	action := func(verb, summary, desc string, body reflect.Type, codes ...rule.Code) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: "tasks." + verb, Method: http.MethodPost, Path: "/tasks/{id}/" + verb, Summary: summary, Description: desc,
			Params: reflect.TypeFor[TaskParams](), Request: body, Response: row,
			Access: accessAgentOrOwner, Owners: owners, Codes: ruleCodes(codes...),
		}
	}
	return []httpwire.Endpoint{
		{
			Name: "tasks.create", Method: http.MethodPost, Path: "/tasks", Summary: "Create a task",
			Description: "Records an open task, owned by the caller with own, or a draft, which never has an owner.",
			Request:     reflect.TypeFor[TaskCreateBody](), Response: row, Status: http.StatusCreated,
			Access: accessAgentOrOwner, Owners: owners, Codes: append(ruleCodes(rule.CodeDraft), codeInvalidBody),
		},
		{
			Name: "tasks.list", Method: http.MethodGet, Path: "/tasks", Summary: "List tasks",
			Description: "Lists the tasks the query selects, by id; without state, open tasks and drafts. With blocking, @me, @user or a name with or without its @, it lists that identity's open tasks another open task or draft directly needs, each with its dependants, unblocks_count and holds_back, by holds_back, then unblocks_count, most first, then id.",
			Query:       reflect.TypeFor[TaskListQuery](), Response: reflect.TypeFor[httpwire.List[TaskRow]](),
			List: true, Access: accessAgentOrOwner, Owners: listOwners, Codes: []errcode.Code{codeBadQuery},
		},
		{
			Name: "overview.get", Method: http.MethodGet, Path: "/overview", Summary: "Overview of work",
			Description: "Answers one path's or project's tasks the caller owns, the ready ones, the blockers of its waiting tasks and the due drafts.",
			Query:       reflect.TypeFor[ScopeQuery](), Response: reflect.TypeFor[OverviewAnswer](),
			Personal: true, Access: accessAgentOrOwner, Owners: owners, Codes: []errcode.Code{codeBadQuery},
		},
		{
			Name: "tasks.get", Method: http.MethodGet, Path: "/tasks/{id}", Summary: "Read a task",
			Description: "Answers one task with its tag and every live poll linked to it, newest first.",
			Params:      reflect.TypeFor[TaskParams](), Response: reflect.TypeFor[TaskAnswer](),
			Access: accessAgentOrOwner, Owners: owners,
		},
		{
			Name: "tasks.update", Method: http.MethodPost, Path: "/tasks/{id}/update", Summary: "Change a task",
			Description: "Changes the fields sent, keeping every omitted one and clearing each one clear names (a member sent as null is refused as invalid_body, so only clear clears it), with the checks and effects of the action rows, if If-Match is the task's tag.",
			Params:      reflect.TypeFor[TaskParams](), Request: reflect.TypeFor[TaskUpdateBody](), Response: row,
			IfMatch: true, Access: accessAgentOrOwner, Owners: owners,
			Codes: append(ruleCodes(rule.CodeDraft, rule.CodeTaken, rule.CodeNotOwner, rule.CodeClosed, rule.CodeTransition), codeInvalidBody),
		},
		action("take", "Take a task", "Makes the caller the task's owner, and with start its current task.", reflect.TypeFor[TakeBody](), rule.CodeDraft, rule.CodeTaken, rule.CodeClosed),
		action("give", "Give a task", "Hands the caller's task to another identity.", reflect.TypeFor[GiveBody](), rule.CodeDraft, rule.CodeNotOwner, rule.CodeClosed),
		action("release", "Release a task", "Leaves the caller's task unowned.", nil, rule.CodeDraft, rule.CodeNotOwner, rule.CodeClosed),
		action("begin", "Begin a task", "Makes the caller's task its current one.", nil, rule.CodeDraft, rule.CodeNotOwner, rule.CodeClosed),
		action("link", "Link a task", "Records that the task needs another; a link that closes a loop is refused.", reflect.TypeFor[LinkBody](), rule.CodeCycle),
		action("unlink", "Unlink a task", "Removes a need of the task; a missing one changes nothing.", reflect.TypeFor[LinkBody]()),
		action("wait", "Wait on a task", "Wakes the caller when the task is done or dropped.", nil, rule.CodeClosed),
		action("done", "Complete a task", "Marks the task done, keeping the note if one is given.", reflect.TypeFor[CloseBody](), rule.CodeDraft, rule.CodeTransition),
		action("drop", "Drop a task", "Marks the task dropped, keeping the note if one is given.", reflect.TypeFor[CloseBody](), rule.CodeTransition),
		action("open", "Promote a draft", "Opens a draft, keeping its record, owned by the caller with own; an open task is answered unchanged.", reflect.TypeFor[OpenBody](), rule.CodeAlreadyOpen, rule.CodeTransition),
		{
			Name: "tasks.take_next", Method: http.MethodPost, Path: "/tasks/take-next", Summary: "Take the next ready task",
			Description: "Not served yet: once the body names exactly one of path and project, answers replay_pending and claims nothing; pick a ready task and take it by id.",
			Request:     reflect.TypeFor[TakeNextBody](), Response: row,
			Access: accessAgentOrOwner, Owners: owners,
			Codes: []errcode.Code{CodeReplayPending, codeInvalidBody},
		},
	}
}

func (s *Server) taskBindings() []httpwire.Binding {
	return []httpwire.Binding{
		bind("tasks.create", s.createTask),
		bind("tasks.list", s.tasks),
		bind("overview.get", s.overview),
		bind("tasks.get", s.task),
		bind("tasks.update", s.updateTask),
		bind("tasks.take", s.take),
		bind("tasks.give", s.give),
		bind("tasks.release", s.act(rule.ActionRelease)),
		bind("tasks.begin", s.act(rule.ActionStart)),
		bind("tasks.link", s.link),
		bind("tasks.unlink", s.unlink),
		bind("tasks.wait", s.wait),
		bind("tasks.done", s.close(rule.ActionDone)),
		bind("tasks.drop", s.close(rule.ActionDrop)),
		bind("tasks.open", s.open),
		bind("tasks.take_next", s.takeNext),
	}
}

func (s *Server) createTask(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, TaskCreateBody, httpwire.None]) (TaskRow, error) {
	b := &c.Body
	tc := &store.TaskCreate{Path: ids.WorkPath(b.Path), Title: string(b.Title), State: rule.Open, By: callerOf(ctx).ID, Own: b.Own}
	if b.State != nil {
		tc.State = *b.State
	}
	if tc.State != rule.Open && tc.State != rule.Draft {
		return TaskRow{}, refuse(codeInvalidBody, "a new task is open or a draft", errcode.FieldErrors{{Path: "state", Code: errcode.FieldEnum}})
	}
	if b.Revisit != nil {
		if tc.State != rule.Draft {
			return TaskRow{}, refuse(codeInvalidBody, "only a draft takes revisit", errcode.FieldErrors{{Path: "revisit", Code: errcode.FieldEnum}})
		}
		tc.Revisit = *b.Revisit
	}
	if b.Body != nil {
		tc.Body = string(*b.Body)
	}
	if b.Project != nil {
		tc.Project = ids.Project(*b.Project)
	}
	w := taskSecrets(&tc.Title, &tc.Body)
	tc.SecretWarnedTitle, tc.SecretWarnedBody = w.title, w.body
	t, err := s.stores.Tasks.CreateTask(ctx, tc)
	return s.warnedAnswer(ctx, w, &t, err)
}

// taskSecret is the secret match of the title and the body a task write
// sends, the rule being the title's when both match.
type taskSecret struct {
	rule        string
	title, body bool
}

// taskSecrets matches the texts that are sent, a nil one being kept.
func taskSecrets(title, body *string) taskSecret {
	var w taskSecret
	var r string
	if body != nil {
		w.rule, w.body = secretwarn.MatchText(*body)
	}
	if title != nil {
		if r, w.title = secretwarn.MatchText(*title); w.title {
			w.rule = r
		}
	}
	return w
}

// warnedAnswer is taskAnswer with the write's own match, rule and field,
// on its row.
func (s *Server) warnedAnswer(ctx context.Context, w taskSecret, t *store.Task, err error) (TaskRow, error) {
	row, err := s.taskAnswer(ctx, t, err)
	if err != nil || !w.title && !w.body {
		return row, err
	}
	row.SecretWarning = &TaskSecretRow{Rule: &w.rule, Field: secretFieldBody}
	if w.title {
		row.SecretWarning.Field = SecretFieldTitle
	}
	slog.WarnContext(ctx, "task matched a secret pattern", "task", int64(row.ID), "field", string(row.SecretWarning.Field))
	return row, nil
}

func (s *Server) tasks(ctx context.Context, c httpwire.Call[httpwire.None, TaskListQuery, httpwire.None, httpwire.None]) (httpwire.List[TaskRow], error) {
	q, err := s.taskQuery(ctx, &c.Query)
	if err != nil {
		return httpwire.List[TaskRow]{}, err
	}
	q.Window = window(ctx, c.Position, c.Backward, c.Limit)
	p, err := s.stores.Tasks.Tasks(ctx, q)
	if err != nil {
		return httpwire.List[TaskRow]{}, err
	}
	rows, err := s.taskRows(ctx, p.Rows)
	if err != nil {
		return httpwire.List[TaskRow]{}, err
	}
	return listOf(c.SealNext, c.SealPrev, rows, &p)
}

// taskQuery answers lq as the store selects it.
func (s *Server) taskQuery(ctx context.Context, lq *TaskListQuery) (*store.TaskQuery, error) {
	q := &store.TaskQuery{States: []rule.State{rule.Open, rule.Draft}, Unowned: lq.Unowned, Due: lq.Due}
	if lq.State != nil {
		q.States, _ = lq.State.states()
	}
	if lq.Path != nil {
		q.Path = ids.WorkPath(*lq.Path)
	}
	if lq.Project != nil {
		q.Project = ids.Project(*lq.Project)
	}
	if lq.Mine {
		if q.Owner = callerOf(ctx).ID; q.Owner == 0 {
			return nil, &httpwire.Error{Code: codeNotFound, Message: msgNoIdentity}
		}
	}
	q.Columns = lq.columns()
	if lq.StaleMS != nil {
		q.UpdatedBefore = s.now().Add(-time.Duration(*lq.StaleMS) * time.Millisecond)
	}
	if lq.Since != nil {
		q.Since = *lq.Since
	}
	switch {
	case lq.Blocking == nil:
	case *lq.Blocking == BlockingMe:
		if q.BlockingID = callerOf(ctx).ID; q.BlockingID == 0 {
			return nil, &httpwire.Error{Code: codeNotFound, Message: msgNoIdentity}
		}
	default:
		if q.Blocking = ids.Name(strings.TrimPrefix(string(*lq.Blocking), "@")); q.Blocking == "" {
			return nil, refuse(codeBadQuery, "blocking names an identity: @me, @user, or a name with or without its @", errcode.FieldErrors{{Path: "blocking", Code: errcode.FieldRequired}})
		}
	}
	return q, nil
}

// columns are the board columns lq's flags select, in column order.
func (lq *TaskListQuery) columns() []rule.Column {
	var cols []rule.Column
	for on, col := range map[*bool]rule.Column{
		&lq.Ready: rule.ColumnAvailable, &lq.Waiting: rule.ColumnWaiting,
		&lq.Queued: rule.ColumnQueued, &lq.InProgress: rule.ColumnInProgress,
	} {
		if *on {
			cols = append(cols, col)
		}
	}
	slices.Sort(cols)
	return cols
}

func (s *Server) overview(ctx context.Context, c httpwire.Call[httpwire.None, ScopeQuery, httpwire.None, httpwire.None]) (OverviewAnswer, error) {
	if (c.Query.Path == nil) == (c.Query.Project == nil) {
		return OverviewAnswer{}, refuse(codeBadQuery, "name exactly one of path and project", errcode.FieldErrors{{Path: fieldPath, Code: errcode.FieldRequired}})
	}
	base := store.TaskQuery{Window: store.Window{Limit: overviewLimit}}
	if c.Query.Path != nil {
		base.Path = ids.WorkPath(*c.Query.Path)
	} else {
		base.Project = ids.Project(*c.Query.Project)
	}
	me := callerOf(ctx).ID
	open := []rule.State{rule.Open}
	mine, ready, due := base, base, base
	mine.States, mine.Owner = open, me
	ready.States, ready.Columns = open, []rule.Column{rule.ColumnAvailable}
	due.States, due.Due = []rule.State{rule.Draft}, true
	var groups [3][]store.Task
	for i, q := range []*store.TaskQuery{&mine, &ready, &due} {
		var err error
		if groups[i], err = s.everyTask(ctx, q); err != nil {
			return OverviewAnswer{}, err
		}
	}
	blockers, err := s.blockers(ctx, groups[0])
	if err != nil {
		return OverviewAnswer{}, err
	}
	var out OverviewAnswer
	for _, g := range []struct {
		to   *[]TaskRow
		rows []store.Task
	}{{&out.Mine, groups[0]}, {&out.Ready, groups[1]}, {&out.Blockers, blockers}, {&out.Due, groups[2]}} {
		if *g.to, err = s.taskRows(ctx, g.rows); err != nil {
			return OverviewAnswer{}, err
		}
	}
	return out, nil
}

// everyTask answers every page of q.
func (s *Server) everyTask(ctx context.Context, q *store.TaskQuery) ([]store.Task, error) {
	var out []store.Task
	for {
		p, err := s.stores.Tasks.Tasks(ctx, q)
		if err != nil {
			return nil, err
		}
		out = append(out, p.Rows...)
		if p.Next == nil {
			return out, nil
		}
		q.Window.After = p.Next
	}
}

// blockers answers the unfinished needs of the waiting tasks among mine,
// each once, by id.
func (s *Server) blockers(ctx context.Context, mine []store.Task) ([]store.Task, error) {
	var needs []ids.Task
	for i := range mine {
		if !mine[i].NeedsDone {
			needs = append(needs, mine[i].Needs...)
		}
	}
	slices.Sort(needs)
	var out []store.Task
	for _, id := range slices.Compact(needs) {
		t, err := s.stores.Tasks.Task(ctx, id)
		if err != nil {
			return nil, err
		}
		if t.State != rule.Done {
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *Server) task(ctx context.Context, c httpwire.Call[TaskParams, httpwire.None, httpwire.None, httpwire.None]) (TaskAnswer, error) {
	t, err := s.stores.Tasks.Task(ctx, ids.Task(c.Params.ID))
	if err != nil {
		return TaskAnswer{}, s.taskError(ctx, err)
	}
	rows, err := s.taskRows(ctx, []store.Task{t})
	if err != nil {
		return TaskAnswer{}, err
	}
	return s.withPolls(ctx, &rows[0])
}

// withPolls is row with every live poll linked to its task, read after
// the task.
func (s *Server) withPolls(ctx context.Context, row *TaskRow) (TaskAnswer, error) {
	ls, err := s.stores.Messages.TaskPolls(ctx, ids.Task(row.ID))
	if err != nil {
		return TaskAnswer{}, err
	}
	out := TaskAnswer{TaskRow: *row, Polls: make([]PollLinkRow, len(ls))}
	for i, l := range ls {
		out.Polls[i] = PollLinkRow{Ref: l.Ref, Question: l.Question, ClosesAt: l.ClosesAt, State: PollOpen}
		if l.Closed {
			out.Polls[i].State = PollClosed
		}
	}
	return out, nil
}

func (s *Server) updateTask(ctx context.Context, c httpwire.Call[TaskParams, httpwire.None, TaskUpdateBody, httpwire.None]) (TaskRow, error) {
	b := &c.Body
	u := &store.TaskUpdate{
		By: callerOf(ctx).ID, State: b.State, Revisit: b.Revisit,
		ClearBody:    slices.Contains(b.Clear, TaskFieldBody),
		ClearProject: slices.Contains(b.Clear, TaskFieldProject),
		ClearRevisit: slices.Contains(b.Clear, TaskFieldRevisit),
	}
	if u.ClearBody && b.Body != nil || u.ClearProject && b.Project != nil || u.ClearRevisit && b.Revisit != nil {
		return TaskRow{}, sentAndCleared()
	}
	if b.Owner != nil {
		u.Owner = new(ids.Name(*b.Owner))
	}
	if b.Project != nil {
		u.Project = new(ids.Project(*b.Project))
	}
	if b.Title != nil {
		u.Title = new(string(*b.Title))
	}
	if b.Body != nil {
		u.Body = new(string(*b.Body))
	}
	if b.Refs != nil {
		refs := make([]string, len(*b.Refs))
		for i, r := range *b.Refs {
			refs[i] = string(r)
		}
		u.Refs = &refs
	}
	w := taskSecrets(u.Title, u.Body)
	u.SecretWarnedTitle, u.SecretWarnedBody = w.title, w.body
	t, err := s.stores.Tasks.UpdateTask(ctx, ids.Task(c.Params.ID), c.IfMatch, u)
	if errors.Is(err, store.ErrNotDraft) {
		return TaskRow{}, refuse(codeInvalidBody, "only a draft takes revisit", errcode.FieldErrors{{Path: "revisit", Code: errcode.FieldEnum}})
	}
	return s.warnedAnswer(ctx, w, &t, err)
}

// act answers the handler of an action row with no body.
func (s *Server) act(a rule.Action) func(context.Context, httpwire.Call[TaskParams, httpwire.None, httpwire.None, httpwire.None]) (TaskRow, error) {
	return func(ctx context.Context, c httpwire.Call[TaskParams, httpwire.None, httpwire.None, httpwire.None]) (TaskRow, error) {
		t, err := s.stores.Tasks.Act(ctx, ids.Task(c.Params.ID), rule.Call{Action: a, Caller: int64(callerOf(ctx).ID)}, false)
		return s.taskAnswer(ctx, &t, err)
	}
}

func (s *Server) close(a rule.Action) func(context.Context, httpwire.Call[TaskParams, httpwire.None, CloseBody, httpwire.None]) (TaskRow, error) {
	return func(ctx context.Context, c httpwire.Call[TaskParams, httpwire.None, CloseBody, httpwire.None]) (TaskRow, error) {
		t, err := s.stores.Tasks.Close(ctx, ids.Task(c.Params.ID), rule.Call{Action: a, Caller: int64(callerOf(ctx).ID)}, string(c.Body.Note))
		return s.taskAnswer(ctx, &t, err)
	}
}

func (s *Server) take(ctx context.Context, c httpwire.Call[TaskParams, httpwire.None, TakeBody, httpwire.None]) (TaskRow, error) {
	t, err := s.stores.Tasks.Act(ctx, ids.Task(c.Params.ID), rule.Call{Action: rule.ActionTake, Caller: int64(callerOf(ctx).ID)}, c.Body.Start)
	return s.taskAnswer(ctx, &t, err)
}

func (s *Server) give(ctx context.Context, c httpwire.Call[TaskParams, httpwire.None, GiveBody, httpwire.None]) (TaskRow, error) {
	t, err := s.stores.Tasks.Give(ctx, ids.Task(c.Params.ID), callerOf(ctx).ID, ids.Name(c.Body.To))
	return s.taskAnswer(ctx, &t, err)
}

func (s *Server) open(ctx context.Context, c httpwire.Call[TaskParams, httpwire.None, OpenBody, httpwire.None]) (TaskRow, error) {
	a := rule.ActionOpen
	if c.Body.Own {
		a = rule.ActionOpenOwn
	}
	t, err := s.stores.Tasks.Act(ctx, ids.Task(c.Params.ID), rule.Call{Action: a, Caller: int64(callerOf(ctx).ID)}, false)
	return s.taskAnswer(ctx, &t, err)
}

func (s *Server) link(ctx context.Context, c httpwire.Call[TaskParams, httpwire.None, LinkBody, httpwire.None]) (TaskRow, error) {
	t, err := s.stores.Tasks.Link(ctx, ids.Task(c.Params.ID), ids.Task(c.Body.Needs))
	return s.taskAnswer(ctx, &t, err)
}

func (s *Server) unlink(ctx context.Context, c httpwire.Call[TaskParams, httpwire.None, LinkBody, httpwire.None]) (TaskRow, error) {
	t, err := s.stores.Tasks.Unlink(ctx, ids.Task(c.Params.ID), ids.Task(c.Body.Needs))
	return s.taskAnswer(ctx, &t, err)
}

func (s *Server) wait(ctx context.Context, c httpwire.Call[TaskParams, httpwire.None, httpwire.None, httpwire.None]) (TaskRow, error) {
	t, err := s.stores.Tasks.Wait(ctx, ids.Task(c.Params.ID), callerOf(ctx).ID)
	return s.taskAnswer(ctx, &t, err)
}

// takeNext claims nothing yet, so a resend changes nothing: it answers
// replay_pending once its body checks pass.
func (*Server) takeNext(_ context.Context, c httpwire.Call[httpwire.None, httpwire.None, TakeNextBody, httpwire.None]) (TaskRow, error) {
	if (c.Body.Path == nil) == (c.Body.Project == nil) {
		return TaskRow{}, refuse(codeInvalidBody, "name exactly one of path and project", errcode.FieldErrors{{Path: fieldPath, Code: errcode.FieldRequired}})
	}
	return TaskRow{}, &httpwire.Error{Code: CodeReplayPending, Message: "take-next is not served yet: pick a ready task and take it by id"}
}

// taskAnswer renders a write's answer t under the names it carries, or
// answers err with a rule refusal as its code.
func (s *Server) taskAnswer(ctx context.Context, t *store.Task, err error) (TaskRow, error) {
	if err != nil {
		return TaskRow{}, s.taskError(ctx, err)
	}
	return taskRowOf(t.Names, t, s.now()), nil
}

// taskError answers a *rule.RefusalError as its wire code, naming the
// action that does what the caller asked or the owner that holds the task.
func (s *Server) taskError(ctx context.Context, err error) error {
	r, ok := errors.AsType[*rule.RefusalError](err)
	if !ok {
		return err
	}
	msg := "refused: " + string(r.Code)
	switch r.Code {
	case rule.CodeDraft:
		msg = "the task is a draft: promote it with open first"
	case rule.CodeAlreadyOpen:
		msg = "the task is already open: use take to own it"
	case rule.CodeTaken:
		msg = "another identity owns the task"
		if refs, nerr := s.refs(ctx, ids.Identity(r.Owner)); nerr == nil && refs[0].Name != "" {
			msg = "@" + string(refs[0].Name) + " owns the task"
		}
	case rule.CodeNotOwner:
		msg = "only the task's owner can do this"
	case rule.CodeClosed:
		msg = "the task is done or dropped"
	case rule.CodeTransition:
		msg = "a " + string(r.From) + " task cannot become " + string(r.To)
	case rule.CodeCycle:
		msg = "the link would make the task need itself"
	}
	return &httpwire.Error{Code: errcode.Code(r.Code), Message: msg}
}

// taskRows renders the rows of a read with every owner under its current
// name, read after them.
func (s *Server) taskRows(ctx context.Context, ts []store.Task) ([]TaskRow, error) {
	var who []ids.Identity
	for i := range ts {
		who = append(who, ts[i].Identities()...)
	}
	names, err := s.stores.Identities.Names(ctx, who)
	if err != nil {
		return nil, err
	}
	now := s.now()
	rows := make([]TaskRow, len(ts))
	for i := range ts {
		rows[i] = taskRowOf(names, &ts[i], now)
	}
	return rows, nil
}

// taskRowOf renders t with its owners under the names names holds.
func taskRowOf(names map[ids.Identity]store.Named, t *store.Task, now time.Time) TaskRow {
	r := TaskRow{
		Created: t.Created, Updated: t.Updated, Tag: t.Tag, State: t.State, Column: t.Rule().Column(),
		Path: wire.WorkPath(t.Path), Title: t.Title, Body: t.Body, Note: t.Note, ID: wire.TaskID(t.ID), NeedsDone: t.NeedsDone, Current: t.Current,
		Refs: nonNil(t.Refs), Needs: nonNil(idsAs[wire.TaskID](t.Needs)), NeededBy: nonNil(idsAs[wire.TaskID](t.NeededBy)),
		ReadySince: instant(t.ReadySince), Closed: instant(t.Closed), Revisit: instant(t.Revisit),
	}
	if t.Owner != 0 {
		r.Owner = new(refOf(names, t.Owner))
	}
	if t.LastOwner != 0 {
		r.LastOwner, r.UnownedSince, r.UnownedReason = new(previousOf(names, t.LastOwner)), instant(t.UnownedSince), new(t.UnownedReason)
	}
	if t.Counted != 0 {
		r.Project = new(wire.ProjectID(t.Counted))
	}
	switch {
	case t.SecretWarnedTitle:
		r.SecretWarning = &TaskSecretRow{Generic: new(true), Field: SecretFieldTitle}
	case t.SecretWarnedBody:
		r.SecretWarning = &TaskSecretRow{Generic: new(true), Field: secretFieldBody}
	}
	if t.Opened != nil {
		r.Opened = new(*t.Opened)
	}
	if t.State == rule.Draft {
		r.Due = new(!t.Revisit.IsZero() && !t.Revisit.After(now))
	}
	if t.Dependants != nil {
		r.UnblocksCount, r.HoldsBack = new(wire.Count(t.UnblocksCount)), new(wire.Count(t.HoldsBack))
		r.Dependants = make([]DependantRow, len(t.Dependants))
		for i, d := range t.Dependants {
			r.Dependants[i] = DependantRow{ID: wire.TaskID(d.ID), Title: d.Title, Column: d.Column, Unblocks: d.Unblocks}
			if d.Owner != 0 {
				r.Dependants[i].Owner = new(refOf(names, d.Owner))
			}
		}
	}
	return r
}

// nonNil is s, or an empty slice for nil, so a list encodes as [].
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
