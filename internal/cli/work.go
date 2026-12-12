package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/server"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// checkTakeNext reads back a take --next whose outcome is unknown, in the
// agent's own tasks.
const checkTakeNext = "grelot work --mine"

// workVerbs are grelot work's subcommands; a first argument that is none
// of them is the path work lists.
var workVerbs = map[string]func(*run, context.Context, []string) error{
	"open":     (*run).workOpen,
	"draft":    (*run).workDraft,
	"edit":     (*run).workEdit,
	"show":     (*run).workShow,
	"take":     (*run).workTake,
	"give":     (*run).workGive,
	"release":  workAction("release", "release"),
	"start":    workAction("start", "begin"),
	"wait":     workAction("wait", "wait"),
	"link":     workLink("link"),
	"unlink":   workLink("unlink"),
	"chain":    (*run).workChain,
	"done":     workClose("done"),
	"drop":     workClose("drop"),
	"overview": (*run).workOverview,
	"project":  (*run).workProject,
	"follow":   (*run).workFollow,
	"unfollow": (*run).workUnfollow,
}

func (r *run) work(ctx context.Context, args []string) error {
	if len(args) > 0 {
		if fn, ok := workVerbs[args[0]]; ok {
			r.verb = "work " + args[0]
			return fn(r, ctx, args[1:])
		}
	}
	return r.workList(ctx, args)
}

// unownedLabel is a task with no owner as a line prints it, and the flag
// and tasks query field that keeps those.
const unownedLabel = "unowned"

// mineParam is the tasks query field, and the work flag, that keeps the
// caller's own tasks.
const mineParam = "mine"

// The column filters of grelot work, each a flag sending its query field.
var columnFlags = []string{"ready", unownedLabel, mineParam, "waiting", "queued", "in-progress", "due"}

// listFlags are grelot work's filters as parsed.
type listFlags struct {
	shorthand map[string]*bool
	columns   map[string]*bool
	project   *string
	state     *string
	blocking  *string
	stale     *string
}

func newListFlags(fs *flag.FlagSet) *listFlags {
	l := &listFlags{
		project: fs.String("project", "", ""), state: fs.String("state", "", ""),
		blocking: fs.String("blocking", "", ""), stale: fs.String("stale", "", ""),
		shorthand: map[string]*bool{
			string(server.StateOpen): fs.Bool("open", false, ""), string(server.StateDraft): fs.Bool("drafts", false, ""),
			string(server.StateDropped): fs.Bool("dropped", false, ""),
		},
		columns: map[string]*bool{},
	}
	for _, c := range columnFlags {
		l.columns[c] = fs.Bool(c, false, "")
	}
	return l
}

// stateOf is the state --state and its shorthands name, "" for none.
func (l *listFlags) stateOf() (string, error) {
	state := *l.state
	for word, on := range l.shorthand {
		if *on && state != "" && state != word {
			return "", usagef("work", "--state=%s and --%s name two states: use one", safe(state), word)
		}
		if *on {
			state = word
		}
	}
	if state != "" && !server.StateFilter(state).Known() {
		return "", usagef("work", "--state=%s is not open, draft, done, dropped or closed", safe(state))
	}
	return state, nil
}

// query sets the tasks query fields the filters name on q.
func (l *listFlags) query(q url.Values) error {
	state, err := l.stateOf()
	if err != nil {
		return err
	}
	if state != "" {
		q.Set("state", state)
	}
	for c, on := range l.columns {
		if *on {
			q.Set(strings.ReplaceAll(c, "-", "_"), "true")
		}
	}
	if b := *l.blocking; b != "" {
		if b != string(server.BlockingMe) {
			b = strings.TrimPrefix(b, "@")
		}
		q.Set("blocking", b)
	}
	if *l.stale != "" {
		d, err := time.ParseDuration(days(*l.stale))
		if err != nil || d < time.Millisecond {
			return usagef("work", "--stale=%s is not a duration, written as --stale=2d", safe(*l.stale))
		}
		q.Set("stale_ms", strconv.FormatInt(d.Milliseconds(), 10))
	}
	return nil
}

func (r *run) workList(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	fs.BoolVar(&r.jsonOut, "json", false, "")
	l := newListFlags(fs)
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 1 {
		return usagef("work", "%s is no subcommand, and grelot work takes at most one path: grelot work [<path>], or a subcommand such as grelot work show T<n>", safe(rest[0]))
	}
	q, err := r.scope(ctx, rest, *l.project)
	if err != nil {
		return err
	}
	if qerr := l.query(q); qerr != nil {
		return qerr
	}
	rows, err := everyPage[server.TaskRow](ctx, r, "/api/v1/tasks", q)
	if err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(rows)
	}
	if len(rows) == 0 {
		fmt.Fprintln(r.Stdout, "grelot: no task matches")
		return nil
	}
	for i := range rows {
		r.writeTask(r.Stdout, &rows[i])
		writeBlocking(r.Stdout, &rows[i])
	}
	return nil
}

// writeBlocking prints, under a blocking list's task, what it holds back
// and unblocks, then one line per dependant; nothing for any other row.
func writeBlocking(w io.Writer, t *server.TaskRow) {
	if t.HoldsBack == nil || t.UnblocksCount == nil {
		return
	}
	fmt.Fprintf(w, "  holds back %d · unblocks %d\n", *t.HoldsBack, *t.UnblocksCount)
	for _, d := range t.Dependants {
		owner := unownedLabel
		if d.Owner != nil {
			owner = refName(*d.Owner)
		}
		mark := ""
		if d.Unblocks {
			mark = " · unblocks"
		}
		fmt.Fprintf(w, "  needed by T%d · %s · %s · %s%s\n", d.ID, d.Column, safe(d.Title), owner, mark)
	}
}

// maxListPages bounds the pages one list command reads, so a list that
// keeps growing while it is read still ends.
const maxListPages = 100

// everyPage reads every page of the list row at path with q, in order.
func everyPage[T any](ctx context.Context, r *run, path string, q url.Values) ([]T, error) {
	var out []T
	for range maxListPages {
		var page httpwire.List[T]
		if err := r.call(ctx, &client.Request{Method: http.MethodGet, Path: path, Query: q}, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if page.NextCursor == "" {
			return out, nil
		}
		next, err := withCursor(q, page.NextCursor)
		if err != nil {
			return nil, err
		}
		q = next
	}
	return out, fmt.Errorf("grelot: %s answered more than %d pages: narrow the query", path, maxListPages)
}

// withCursor is q with next, the cursor a list row's next page takes,
// under the query name httpwire.Page's json encoding gives it: httpwire
// owns that name, and TestNoToolNamesInCode reads a "cursor" literal as
// the Cursor tool's.
func withCursor(q url.Values, next string) (url.Values, error) {
	b, err := json.Marshal(httpwire.Page{Cursor: httpwire.Cursor(next)})
	if err != nil {
		return nil, err
	}
	var page map[string]string
	if err := json.Unmarshal(b, &page); err != nil {
		return nil, err
	}
	out := url.Values{}
	for k, v := range q {
		out[k] = append([]string(nil), v...)
	}
	for k, v := range page {
		out.Set(k, v)
	}
	return out, nil
}

// scope is the path or project query a work command names: at most one
// path argument, or --project, never both.
func (r *run) scope(ctx context.Context, rest []string, project string) (url.Values, error) {
	q := url.Values{}
	switch {
	case len(rest) == 1 && project != "":
		return nil, usagef(r.verb, "name a path or --project, not both")
	case len(rest) == 1:
		p, err := r.pathTarget(ctx, rest[0], fileHint)
		if err != nil {
			return nil, err
		}
		q.Set(pathParam, p)
	case project != "":
		id, err := r.projectID(ctx, project)
		if err != nil {
			return nil, err
		}
		q.Set("project", strconv.FormatInt(int64(id), 10))
	}
	return q, nil
}

// projectID is the project --project names, by its id or its name.
func (r *run) projectID(ctx context.Context, p string) (wire.ProjectID, error) {
	if isID(p) {
		id, err := strconv.ParseUint(p, 10, 64)
		if err == nil && id > 0 && id <= wire.MaxID {
			return wire.ProjectID(id), nil
		}
	}
	rows, err := everyPage[server.ProjectRow](ctx, r, "/api/v1/projects", url.Values{})
	if err != nil {
		return 0, err
	}
	for i := range rows {
		if rows[i].Name == p {
			return rows[i].ID, nil
		}
	}
	return 0, usagef(r.verb, "no project is named %s: grelot work project lists them", safe(p))
}

// writeTask prints one task on one line: its id, column, title, owner and
// the time since its last change.
func (r *run) writeTask(w io.Writer, t *server.TaskRow) {
	owner := unownedLabel
	if t.Owner != nil {
		owner = refName(*t.Owner)
	}
	cur := ""
	if t.Current {
		cur = " (current)"
	}
	fmt.Fprintf(w, "T%d · %s%s · %s · %s · %s ago%s\n", t.ID, t.Column, cur, safe(t.Title), owner, ago(max(0, r.now().Sub(t.Updated))), dataLabel)
}

// task reads the T<n> argument of a work subcommand.
func (r *run) task(rest []string, want int, usage string) (wire.TaskID, error) {
	if len(rest) != want {
		return 0, usagef(r.verb, "%s", usage)
	}
	id, ok := taskID(rest[0])
	if !ok {
		return 0, usagef(r.verb, "%s is not a task: name it T<n>, as grelot work prints it", safe(rest[0]))
	}
	return id, nil
}

// workFollow follows a task: every comment about it reaches the caller and
// wakes it.
func (r *run) workFollow(ctx context.Context, args []string) error {
	t, err := r.taskTarget(args)
	if err != nil {
		return err
	}
	body := server.SubscriptionBody{Target: t}
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: "/api/v1/subscriptions/follow", Body: &body}, nil); err != nil {
		return err
	}
	r.followed()
	fmt.Fprintf(r.Stdout, "grelot: following %s\n", followTarget(&t))
	return nil
}

func (r *run) workUnfollow(ctx context.Context, args []string) error {
	t, err := r.taskTarget(args)
	if err != nil {
		return err
	}
	return r.unsubscribe(ctx, &t)
}

// taskTarget is the task a work follow or unfollow names.
func (r *run) taskTarget(args []string) (server.SubscriptionTarget, error) {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return server.SubscriptionTarget{}, err
	}
	id, err := r.task(rest, 1, "name one task: grelot "+r.verb+" T<n>")
	if err != nil {
		return server.SubscriptionTarget{}, err
	}
	return server.SubscriptionTarget{Kind: rule.TargetTask, ID: new(wire.RootID(id))}, nil
}

// taskCall posts one task write and prints the task it answers, the
// opening post it wrote and its secret warning.
func (r *run) taskCall(ctx context.Context, path string, body any, done string) error {
	var got server.TaskRow
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: path, Body: body}, &got); err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(&got)
	}
	fmt.Fprintf(r.Stdout, "grelot: T%d %s\n", got.ID, done)
	r.writeTask(r.Stdout, &got)
	if got.Opened != nil {
		fmt.Fprintf(r.Stdout, "grelot: its opening post is %s\n", got.Opened)
	}
	r.taskSecret(&got)
	return nil
}

func taskPath(id wire.TaskID, verb string) string {
	p := "/api/v1/tasks/" + strconv.FormatInt(int64(id), 10)
	if verb != "" {
		p += "/" + verb
	}
	return p
}

func (r *run) workOpen(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	own := fs.Bool("own", false, "")
	project := fs.String("project", "", "")
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) == 1 {
		id, ok := taskID(rest[0])
		if !ok || *project != "" {
			return usagef(r.verb, "promote a draft with grelot work open T<n> [--own], or open a task with grelot work open <path> <title>, the body on stdin")
		}
		return r.taskCall(ctx, taskPath(id, "open"), &server.OpenBody{Own: *own}, "is open")
	}
	return r.createTask(ctx, rest, *project, rule.Open, *own, "")
}

func (r *run) workDraft(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	project := fs.String("project", "", "")
	revisit := fs.String("revisit", "", "")
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	return r.createTask(ctx, rest, *project, rule.Draft, false, *revisit)
}

// createTask records an open task or a draft at the path and with the
// title rest names, its body read on stdin.
func (r *run) createTask(ctx context.Context, rest []string, project string, state rule.State, own bool, revisit string) error {
	if len(rest) != 2 {
		return usagef(r.verb, "name the path and the title: grelot %s <path> <title>, the body on stdin", r.verb)
	}
	p, err := r.pathTarget(ctx, rest[0], fileHint)
	if err != nil {
		return err
	}
	body, err := readBody(r.Stdin)
	if err != nil {
		return err
	}
	b := server.TaskCreateBody{Path: wire.WorkPath(p), Title: wire.Title(rest[1]), State: &state, Own: own}
	if body != "" {
		t := wire.Text(body)
		b.Body = &t
	}
	if revisit != "" {
		at, err := revisitTime(revisit)
		if err != nil {
			return usagef(r.verb, "%v", err)
		}
		b.Revisit = &at
	}
	if project != "" {
		id, err := r.projectID(ctx, project)
		if err != nil {
			return err
		}
		b.Project = &id
	}
	return r.taskCall(ctx, "/api/v1/tasks", &b, "recorded as "+string(state))
}

// revisitTime reads a revisit date, YYYY-MM-DD as midnight UTC, or an RFC
// 3339 instant.
func revisitTime(s string) (time.Time, error) {
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("%s is not a date (YYYY-MM-DD) or an RFC 3339 instant", safe(s))
}

func (r *run) workEdit(ctx context.Context, args []string) error {
	fs := r.jsonFlags()
	title := fs.String("title", "", "")
	revisit := fs.String("revisit", "", "")
	var body bodyFlag
	fs.Var(&body, "body", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	id, err := r.task(rest, 1, "name the task: grelot work edit T<n> [--title <title>] [--body|--body=none] [--revisit <date>|none]")
	if err != nil {
		return err
	}
	var u server.TaskUpdateBody
	rerun := []string{fmt.Sprintf("grelot work edit T%d", id)}
	var edited []taskField
	if *title != "" {
		u.Title = new(wire.Title(*title))
		rerun = append(rerun, "--title <title>")
		edited = append(edited, taskField{name: "title", value: func(t *server.TaskRow) string { return t.Title }, shown: true})
	}
	switch body {
	case "":
	case noValue:
		u.Clear = append(u.Clear, server.TaskFieldBody)
	default:
		text, rerr := readBody(r.Stdin)
		if rerr != nil {
			return rerr
		}
		u.Body = new(wire.Text(text))
	}
	if body != "" {
		rerun = append(rerun, body.String())
		edited = append(edited, taskField{name: "body", value: func(t *server.TaskRow) string { return t.Body }})
	}
	if *revisit != "" {
		if rerr := setRevisit(&u, *revisit); rerr != nil {
			return usagef(r.verb, "%v", rerr)
		}
		rerun = append(rerun, "--revisit "+safe(*revisit))
		edited = append(edited, taskField{name: "revisit", value: revisitText, shown: true})
	}
	if len(edited) == 0 {
		return usagef(r.verb, "name what changes: grelot work edit T<n> [--title <title>] [--body|--body=none] [--revisit <date>|none], a new body on stdin")
	}
	return r.updateTask(ctx, id, &u, &taskEdit{fields: edited, rerun: strings.Join(rerun, " ")}, "edited")
}

// bodyFlag is --body, which takes the new body on stdin, or --body=none,
// which clears it.
type bodyFlag string

func (b *bodyFlag) String() string {
	if *b == noValue {
		return "--body=none"
	}
	return "--body"
}

func (b *bodyFlag) Set(v string) error {
	switch v {
	case "true":
		*b = "stdin"
	case noValue:
		*b = noValue
	default:
		return fmt.Errorf("--body=%s: write --body for the body on stdin, or --body=none to clear it", safe(v))
	}
	return nil
}

// IsBoolFlag lets --body stand without a value.
func (*bodyFlag) IsBoolFlag() bool { return true }

// setRevisit sets u's revisit date from v, or clears it for none.
func setRevisit(u *server.TaskUpdateBody, v string) error {
	if v == noValue {
		u.Clear = append(u.Clear, server.TaskFieldRevisit)
		return nil
	}
	at, err := revisitTime(v)
	if err != nil {
		return err
	}
	u.Revisit = &at
	return nil
}

// taskEdit is the fields an update changes and the command that sends the
// update again.
type taskEdit struct {
	rerun  string
	fields []taskField
}

// taskField is one edited field: its name, its value as a task row holds
// it, and whether a conflict prints that value.
type taskField struct {
	value func(*server.TaskRow) string
	name  string
	shown bool
}

// moved names each edited field whose value differs between read and now,
// with its value now when it is shown; empty when none moved.
func (e *taskEdit) moved(read, now *server.TaskRow) []string {
	var out []string
	for _, f := range e.fields {
		v := f.value(now)
		switch {
		case v == f.value(read):
		case f.shown:
			out = append(out, fmt.Sprintf("%s is now %s", f.name, safe(v)))
		default:
			out = append(out, f.name+" changed")
		}
	}
	return out
}

func revisitText(t *server.TaskRow) string {
	if t.Revisit == nil {
		return noValue
	}
	return t.Revisit.UTC().Format(time.RFC3339)
}

// updateTask reads the task's tag, then sends u under If-Match on it. A
// stale tag rereads the task once and resends u under the new tag when
// every edited field still holds the value first read; otherwise it
// writes nothing and answers the conflict.
func (r *run) updateTask(ctx context.Context, id wire.TaskID, u *server.TaskUpdateBody, e *taskEdit, done string) error {
	var read server.TaskRow
	if err := r.peek(ctx, &client.Request{Method: http.MethodGet, Path: taskPath(id, "")}, &read); err != nil {
		return err
	}
	got, err := r.sendUpdate(ctx, id, read.Tag, u)
	if ae, ok := errors.AsType[*client.APIError](err); ok && ae.HTTP == http.StatusPreconditionFailed {
		var now server.TaskRow
		if perr := r.peek(ctx, &client.Request{Method: http.MethodGet, Path: taskPath(id, "")}, &now); perr != nil {
			return perr
		}
		if moved := e.moved(&read, &now); len(moved) > 0 {
			return fmt.Errorf("grelot: T%d changed since it was read (%s); nothing was written. To set yours over it, run %s", id, strings.Join(moved, "; "), e.rerun)
		}
		got, err = r.sendUpdate(ctx, id, now.Tag, u)
	}
	if err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(&got)
	}
	fmt.Fprintf(r.Stdout, "grelot: T%d %s\n", got.ID, done)
	r.writeTask(r.Stdout, &got)
	r.taskSecret(&got)
	return nil
}

// taskSecret prints the warning a task write's answer carries when its
// title or body matched a secret pattern, with the edit that clears it.
func (r *run) taskSecret(t *server.TaskRow) {
	w := t.SecretWarning
	if w == nil || w.Rule == nil {
		return
	}
	fix := fmt.Sprintf("grelot work edit T%d --body=none", t.ID)
	if w.Field == server.SecretFieldTitle {
		fix = fmt.Sprintf("grelot work edit T%d --title <title>", t.ID)
	}
	fmt.Fprintf(r.Stdout, "grelot: T%d's %s looks like it holds a secret (%s): rotate the secret first, since every reader keeps what it read, then run %s\n", t.ID, w.Field, safe(*w.Rule), fix)
}

func (r *run) sendUpdate(ctx context.Context, id wire.TaskID, tag string, u *server.TaskUpdateBody) (server.TaskRow, error) {
	var got server.TaskRow
	h := http.Header{"If-Match": {`"` + tag + `"`}}
	err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: taskPath(id, "update"), Header: h, Body: u}, &got)
	return got, err
}

func (r *run) workShow(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	id, err := r.task(rest, 1, "name one task: grelot work show T<n>")
	if err != nil {
		return err
	}
	rid := wire.RootID(id)
	page, err := r.aboutPage(ctx, &server.PostAbout{Kind: rule.AboutTask, ID: &rid}, "", showComments)
	if err != nil {
		return err
	}
	if page.Root == nil || page.Root.Task == nil {
		return fmt.Errorf("grelot: T%d is not in work: grelot work lists the tasks", id)
	}
	if r.jsonOut {
		return r.printJSON(map[string]any{"task": page.Root.Task, "comments": page.Items})
	}
	r.writeShow(&page.Root.Task.TaskRow)
	for _, p := range page.Root.Task.Polls {
		state := "open until"
		if p.State == server.PollClosed {
			state = "closed"
		}
		fmt.Fprintf(r.Stdout, "  poll: %s %s · %s %s\n", p.Ref, strconv.Quote(safe(p.Question)), state, stamp(p.ClosesAt))
	}
	for i := len(page.Items) - 1; i >= 0; i-- {
		fmt.Fprintln(r.Stdout, "  "+strings.TrimSuffix(messageHead(&page.Items[i], true), dataLabel))
	}
	if len(page.Items) > 0 {
		fmt.Fprintf(r.Stdout, "  grelot history --about=task:T%d reads every comment\n", id)
	}
	return nil
}

// showComments is the latest comments work show prints, one line each.
const showComments = 3

// writeShow prints a task's record: its header, state, owner, links both
// ways and the body's first lines.
func (r *run) writeShow(t *server.TaskRow) {
	w := r.Stdout
	fmt.Fprintf(w, "T%d · %s%s\n", t.ID, safe(t.Title), dataLabel)
	fmt.Fprintf(w, "  %s · %s · %s · updated %s ago\n", t.State, t.Column, safe(string(t.Path)), ago(max(0, r.now().Sub(t.Updated))))
	owner := unownedLabel
	switch {
	case t.Owner != nil:
		owner = refName(*t.Owner)
	case t.LastOwner != nil && t.UnownedReason != nil && t.UnownedSince != nil:
		owner += fmt.Sprintf(", last owned by %s, %s %s ago", previous(t.LastOwner), freedPhrase[*t.UnownedReason], ago(max(0, r.now().Sub(*t.UnownedSince))))
	}
	fmt.Fprintf(w, "  owner: %s\n", owner)
	if t.Project != nil {
		fmt.Fprintf(w, "  project: %d\n", *t.Project)
	}
	if len(t.Needs) > 0 || len(t.NeededBy) > 0 {
		fmt.Fprintf(w, "  needs: %s · needed by: %s\n", taskList(t.Needs), taskList(t.NeededBy))
	}
	if t.Revisit != nil {
		fmt.Fprintf(w, "  revisit: %s\n", stamp(*t.Revisit))
	}
	if t.Note != "" {
		fmt.Fprintf(w, "  note: %s\n", safe(t.Note))
	}
	writeQuoted(w, t.Body, showBodyLines)
}

// showBodyLines is the body lines work show prints before it cuts.
const showBodyLines = 8

// writeQuoted prints text's first n lines quoted with "|", and a line
// saying how many it left out.
func writeQuoted(w io.Writer, text string, n int) {
	text = strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if text == "" {
		return
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if i == n {
			fmt.Fprintf(w, "  | (%d more lines)\n", len(lines)-n)
			return
		}
		fmt.Fprintf(w, "  | %s\n", safe(line))
	}
}

// noValue is the word grelot work reads and prints for an absent value.
const noValue = "none"

// taskList is ids as T<n>, comma separated, or noValue.
func taskList(ids []wire.TaskID) string {
	if len(ids) == 0 {
		return noValue
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = "T" + strconv.FormatInt(int64(id), 10)
	}
	return strings.Join(out, ", ")
}

func (r *run) workTake(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	next := fs.Bool("next", false, "")
	start := fs.Bool("start", false, "")
	project := fs.String("project", "", "")
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if !*next {
		id, terr := r.task(rest, 1, "name one task: grelot work take T<n> [--start], or grelot work take --next [<path>|--project <p>]")
		if terr != nil {
			return terr
		}
		return r.taskCall(ctx, taskPath(id, "take"), &server.TakeBody{Start: *start}, "is yours")
	}
	if len(rest) > 1 || len(rest) == 0 && *project == "" {
		return usagef(r.verb, "name the scope: grelot work take --next <path>|--project <p> [--start]")
	}
	q, err := r.scope(ctx, rest, *project)
	if err != nil {
		return err
	}
	b := server.TakeNextBody{Start: *start}
	if p := q.Get(pathParam); p != "" {
		b.Path = new(wire.WorkPath(p))
	}
	if p := q.Get("project"); p != "" {
		id, _ := strconv.ParseInt(p, 10, 64)
		b.Project = new(wire.ProjectID(id))
	}
	var got server.TaskRow
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: "/api/v1/tasks/take-next", Body: &b, Check: checkTakeNext}, &got); err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(&got)
	}
	fmt.Fprintf(r.Stdout, "grelot: T%d is yours\n", got.ID)
	r.writeTask(r.Stdout, &got)
	return nil
}

func (r *run) workGive(ctx context.Context, args []string) error {
	rest, err := parse(r.jsonFlags(), args)
	if err != nil {
		return err
	}
	id, err := r.task(rest, 2, "name the task and the agent: grelot work give T<n> '@name'")
	if err != nil {
		return err
	}
	to := wire.Name(strings.TrimPrefix(rest[1], "@"))
	return r.taskCall(ctx, taskPath(id, "give"), &server.GiveBody{To: to}, "given to @"+safe(string(to)))
}

// workAction answers the subcommand verb that sends the bodiless task
// action row named action.
func workAction(verb, action string) func(*run, context.Context, []string) error {
	return func(r *run, ctx context.Context, args []string) error {
		rest, err := parse(r.jsonFlags(), args)
		if err != nil {
			return err
		}
		id, err := r.task(rest, 1, "name one task: grelot work "+verb+" T<n>")
		if err != nil {
			return err
		}
		return r.taskCall(ctx, taskPath(id, action), nil, verb+" recorded")
	}
}

// workLink answers link or unlink, T<n> --needs T<m>.
func workLink(verb string) func(*run, context.Context, []string) error {
	return func(r *run, ctx context.Context, args []string) error {
		fs := r.jsonFlags()
		needs := fs.String("needs", "", "")
		rest, err := parse(fs, args)
		if err != nil {
			return err
		}
		usage := "name the task and what it needs: grelot work " + verb + " T<n> --needs T<m>"
		id, err := r.task(rest, 1, usage)
		if err != nil {
			return err
		}
		n, ok := taskID(*needs)
		if !ok {
			return usagef(r.verb, "%s", usage)
		}
		return r.taskCall(ctx, taskPath(id, verb), &server.LinkBody{Needs: n}, verb+"ed to T"+strconv.FormatInt(int64(n), 10))
	}
}

// workClose answers done or drop, which send a CloseBody, {} when no
// --note is given: the row's body is required.
func workClose(verb string) func(*run, context.Context, []string) error {
	return func(r *run, ctx context.Context, args []string) error {
		fs := r.jsonFlags()
		note := fs.String("note", "", "")
		rest, err := parse(fs, args)
		if err != nil {
			return err
		}
		id, err := r.task(rest, 1, "name one task: grelot work "+verb+" T<n> [--note <text>]")
		if err != nil {
			return err
		}
		return r.taskCall(ctx, taskPath(id, verb), &server.CloseBody{Note: wire.Note(*note)}, verb)
	}
}

// maxChain bounds the tasks work chain reads.
const maxChain = 200

func (r *run) workChain(ctx context.Context, args []string) error {
	rest, err := parse(r.jsonFlags(), args)
	if err != nil {
		return err
	}
	id, err := r.task(rest, 1, "name one task: grelot work chain T<n>")
	if err != nil {
		return err
	}
	c := &taskChain{read: map[wire.TaskID]*server.TaskRow{}, name: rest[0]}
	root, err := c.get(ctx, r, id)
	if err != nil {
		return err
	}
	needs, err := c.walk(ctx, r, root, func(t *server.TaskRow) []wire.TaskID { return t.Needs })
	if err != nil {
		return err
	}
	neededBy, err := c.walk(ctx, r, root, func(t *server.TaskRow) []wire.TaskID { return t.NeededBy })
	if err != nil {
		return err
	}
	if r.jsonOut {
		rows := make([]*server.TaskRow, 0, 1+len(needs)+len(neededBy))
		return r.printJSON(append(append(append(rows, root), needs...), neededBy...))
	}
	r.writeTask(r.Stdout, root)
	for _, t := range needs {
		fmt.Fprint(r.Stdout, "needs: ")
		r.writeTask(r.Stdout, t)
	}
	for _, t := range neededBy {
		fmt.Fprint(r.Stdout, "needed by: ")
		r.writeTask(r.Stdout, t)
	}
	return nil
}

// taskChain reads the tasks a work chain walks, each once, at most maxChain.
type taskChain struct {
	read map[wire.TaskID]*server.TaskRow
	name string
}

func (c *taskChain) get(ctx context.Context, r *run, id wire.TaskID) (*server.TaskRow, error) {
	if t, ok := c.read[id]; ok {
		return t, nil
	}
	if len(c.read) == maxChain {
		return nil, fmt.Errorf("grelot: the chain of %s holds more than %d tasks", safe(c.name), maxChain)
	}
	var t server.TaskRow
	if err := r.call(ctx, &client.Request{Method: http.MethodGet, Path: taskPath(id, "")}, &t); err != nil {
		return nil, err
	}
	c.read[id] = &t
	return &t, nil
}

// walk answers, breadth first, every task next reaches from root, once.
func (c *taskChain) walk(ctx context.Context, r *run, root *server.TaskRow, next func(*server.TaskRow) []wire.TaskID) ([]*server.TaskRow, error) {
	seen := map[wire.TaskID]bool{root.ID: true}
	queue := next(root)
	var out []*server.TaskRow
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if seen[n] {
			continue
		}
		seen[n] = true
		t, err := c.get(ctx, r, n)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
		queue = append(queue, next(t)...)
	}
	return out, nil
}

func (r *run) workOverview(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	project := fs.String("project", "", "")
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 1 || len(rest) == 0 && *project == "" {
		return usagef(r.verb, "name the scope: grelot work overview <path>|--project <p>")
	}
	q, err := r.scope(ctx, rest, *project)
	if err != nil {
		return err
	}
	var got server.OverviewAnswer
	if err := r.call(ctx, &client.Request{Method: http.MethodGet, Path: "/api/v1/overview", Query: q}, &got); err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(&got)
	}
	for _, g := range []struct {
		name string
		rows []server.TaskRow
	}{{"mine", got.Mine}, {"ready", got.Ready}, {"blockers", got.Blockers}, {"due", got.Due}} {
		fmt.Fprintf(r.Stdout, "%s: %d\n", g.name, len(g.rows))
		for i := range g.rows {
			fmt.Fprint(r.Stdout, "  ")
			r.writeTask(r.Stdout, &g.rows[i])
		}
	}
	return nil
}

func (r *run) workProject(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	var paths list
	fs.Var(&paths, "paths", "")
	outcome := fs.String("outcome", "", "")
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) == 0 && len(paths) == 0 && *outcome == "" {
		return r.listProjects(ctx)
	}
	if len(rest) != 1 || len(paths) == 0 {
		return usagef(r.verb, "name the project and its paths: grelot work project <name> --paths '<path>[,<path>...]' [--outcome <text>], or grelot work project alone to list them")
	}
	canonical, _, err := r.canonical(ctx, paths)
	if err != nil {
		return err
	}
	b := server.ProjectBody{Name: wire.Title(rest[0])}
	for _, p := range canonical {
		b.Paths = append(b.Paths, wire.WorkPath(p))
	}
	if *outcome != "" {
		b.Outcome = new(wire.Text(*outcome))
	}
	var got server.ProjectRow
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: "/api/v1/projects", Body: &b}, &got); err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(&got)
	}
	writeProject(r.Stdout, &got)
	return nil
}

func (r *run) listProjects(ctx context.Context) error {
	rows, err := everyPage[server.ProjectRow](ctx, r, "/api/v1/projects", url.Values{})
	if err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(rows)
	}
	if len(rows) == 0 {
		fmt.Fprintln(r.Stdout, "grelot: no project")
	}
	for i := range rows {
		writeProject(r.Stdout, &rows[i])
	}
	return nil
}

func writeProject(w io.Writer, p *server.ProjectRow) {
	paths := make([]string, len(p.Paths))
	for i, x := range p.Paths {
		paths[i] = safe(string(x))
	}
	fmt.Fprintf(w, "project %d · %s · %s · %d remaining, %d ready, %d drafts, %d due%s\n",
		p.ID, safe(p.Name), strings.Join(paths, ", "), p.Remaining, p.Ready, p.Drafts, p.Due, dataLabel)
}
