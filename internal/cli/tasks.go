package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/grelot/internal/client"
)

const tasksPath = "/api/tasks"

const (
	// theUser is the owner a task waits for a person under.
	theUser = "user"
	// Two of the states, which are also what one does to a task.
	open, draft = "open", "draft"
	free        = "free"
)

// taskID reads a task's number, T31.
func taskID(s string) (int, bool) {
	n, ok := strings.CutPrefix(strings.ToUpper(s), "T")
	if !ok {
		return 0, false
	}
	return messageID(n)
}

func tid(n int) string { return "T" + strconv.Itoa(n) }

func tids(l []int) string {
	out := make([]string, len(l))
	for i, n := range l {
		out[i] = tid(n)
	}
	return strings.Join(out, ", ")
}

// tasks lists tasks.
func (r *run) tasks(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	mine := fs.Bool("mine", false, "")
	of := fs.String("of", "", "")
	picks := map[string]*bool{"ready": fs.Bool("ready", false, ""), "drafts": fs.Bool("drafts", false, ""), "closed": fs.Bool("closed", false, "")}
	asJSON := fs.Bool("json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 1 {
		return usagef(r.verb, "name one path at most: grelot tasks [<path>] [--mine] [--ready] [--drafts] [--closed] [--of @name]")
	}
	r.statusShown = *asJSON // then the answer is one JSON document
	q := url.Values{}
	for name, on := range picks {
		if *on {
			q.Set(name, "true")
		}
	}
	if len(rest) == 1 {
		if rest[0], err = r.place(ctx, rest[0]); err != nil {
			return err
		}
		q.Set(pathParam, rest[0])
	}
	if *mine {
		if *of, err = r.myName(ctx); err != nil {
			return err
		}
	}
	if *of != "" {
		q.Set("of", strings.TrimPrefix(*of, "@"))
	}
	return r.showTasks(ctx, q, *asJSON)
}

func (r *run) showTasks(ctx context.Context, q url.Values, asJSON bool) error {
	var got client.Tasks
	if err := r.ask(ctx, &client.Request{Method: http.MethodGet, Path: tasksPath, Query: q}, &got); err != nil {
		return err
	}
	if asJSON {
		return r.printJSON(&got)
	}
	fmt.Fprintf(r.Stdout, "grelot: %d open, %d ready, %d %s%s\n", got.Open, got.Ready, got.Drafts, plural(got.Drafts, "draft"), dataLabel)
	for i := range got.Tasks {
		writeTaskLine(r.Stdout, &got.Tasks[i], r.now())
	}
	return nil
}

// myName asks for this session's name.
func (r *run) myName(ctx context.Context) (string, error) {
	var me client.Myself
	err := r.ask(ctx, &client.Request{Method: http.MethodGet, Path: agentPath}, &me)
	return me.You.Name, err
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}

func owner(name string) string {
	if name == theUser {
		return "waits for the person"
	}
	return "@" + safe(name)
}

// writeTaskLine prints a task on one line: how it stands, where, and its
// title.
func writeTaskLine(w io.Writer, t *client.Task, now time.Time) {
	parts := []string{tid(t.ID) + " " + standing(t, now)}
	if len(t.WaitsFor) > 0 && t.State == open {
		parts = append(parts, "needs "+tids(t.WaitsFor))
	}
	if t.HoldsUp > 0 {
		parts = append(parts, fmt.Sprintf("%d wait for it", t.HoldsUp))
	}
	fmt.Fprintf(w, "%s · %s · %s\n", strings.Join(parts, " · "), safe(t.Path), safe(t.Title))
}

// standing says in few words how a task stands.
func standing(t *client.Task, now time.Time) string {
	switch {
	case t.State == draft && t.Again != nil && !t.Again.After(now):
		return "draft, to be looked at again since " + t.Again.Format(time.DateOnly)
	case t.State == draft && t.Again != nil:
		return "draft, look at it again on " + t.Again.Format(time.DateOnly)
	case t.State != open:
		return t.State
	case t.Owner != "":
		return owner(t.Owner)
	case t.LastOwner != "" && t.Until != nil:
		return fmt.Sprintf("free, @%s had it until %s", safe(t.LastOwner), stamp(*t.Until))
	case t.Ready:
		return "ready"
	}
	return free
}

// taskVerbs are the words after grelot task.
var taskVerbs = map[string]func(*run, context.Context, []string) error{
	open:     func(r *run, ctx context.Context, args []string) error { return r.taskNew(ctx, args, false) },
	draft:    func(r *run, ctx context.Context, args []string) error { return r.taskNew(ctx, args, true) },
	"show":   (*run).taskShow,
	"take":   (*run).taskTake,
	"give":   (*run).taskGive,
	free:     func(r *run, ctx context.Context, args []string) error { return r.taskAct(ctx, args, free, nil) },
	"done":   func(r *run, ctx context.Context, args []string) error { return r.taskEnd(ctx, args, false) },
	"drop":   func(r *run, ctx context.Context, args []string) error { return r.taskEnd(ctx, args, true) },
	"change": (*run).taskChange,
}

func (r *run) task(ctx context.Context, args []string) error {
	if len(args) > 0 {
		if fn, ok := taskVerbs[args[0]]; ok {
			return fn(r, ctx, args[1:])
		}
		if _, ok := taskID(args[0]); ok && len(args) == 1 {
			return r.taskShow(ctx, args)
		}
		if args[0] == "--help" || args[0] == "-h" {
			return errHelp
		}
	}
	return usagef(r.verb, "say what to do: open, draft, show, take, give, free, done, drop or change; grelot tasks lists them")
}

// needsFlag reads --needs: T1,T2, or none.
type needsFlag struct {
	ids []int
	set bool
}

func (n *needsFlag) String() string { return tids(n.ids) }

func (n *needsFlag) Set(v string) error {
	n.set = true
	if v == "none" {
		n.ids = []int{}
		return nil
	}
	for s := range strings.SplitSeq(v, ",") {
		id, ok := taskID(strings.TrimSpace(s))
		if !ok {
			return fmt.Errorf("%q is no task: write --needs T1,T2, or --needs none", s)
		}
		n.ids = append(n.ids, id)
	}
	return nil
}

// day reads a date of --again: that day at midnight UTC.
func day(s string) (time.Time, error) {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return t, fmt.Errorf("%q is no day: write it as 2027-01-31", s)
	}
	return t, nil
}

func (r *run) taskNew(ctx context.Context, args []string, idea bool) error {
	fs := flags(r.verb)
	var needs needsFlag
	fs.Var(&needs, "needs", "")
	whose := fs.String("for", "", "")
	mine := fs.Bool("mine", false, "")
	again := fs.String("again", "", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return usagef(r.verb, "name the path and the title: grelot task open <path> \"<title>\" [--needs T1,T2] [--mine | --for '@name'], or grelot task draft <path> \"<title>\" [--again 2027-01-31]; more text on stdin")
	}
	body := map[string]any{"title": rest[1], draft: idea}
	if body[pathParam], err = r.place(ctx, rest[0]); err != nil {
		return err
	}
	if needs.set {
		body["needs"] = needs.ids
	}
	if *again != "" {
		if body["again"], err = day(*again); err != nil {
			return usagef(r.verb, "%v", err)
		}
	}
	if *mine {
		if *whose, err = r.myName(ctx); err != nil {
			return err
		}
	}
	if *whose != "" {
		body["for"] = strings.TrimPrefix(*whose, "@")
	}
	text, err := r.optionalText()
	if err != nil {
		return err
	}
	if text != "" {
		body["text"] = text
	}
	return r.taskCall(ctx, http.MethodPost, tasksPath, body, "is written down")
}

// optionalText is the text on stdin, "" when none was piped in.
func (r *run) optionalText() (string, error) {
	if !r.StdinPiped {
		return "", nil
	}
	text, err := readBody(r.Stdin)
	if errors.Is(err, errNoText) {
		return "", nil
	}
	return text, err
}

// taskCall changes a task and says how it stands now and whom that wakes.
func (r *run) taskCall(ctx context.Context, method, path string, body any, done string) error {
	var got client.TaskDone
	if err := r.call(ctx, method, path, body, &got); err != nil {
		return err
	}
	fmt.Fprintf(r.Stdout, "grelot: %s %s: %s\n", tid(got.Task.ID), done, safe(got.Task.Title))
	if got.Task.Owner == theUser {
		fmt.Fprintln(r.Stdout, "grelot: it waits for the person: tell them too, nothing here does")
	}
	if len(got.Task.WaitsFor) > 0 && got.Task.State == open {
		fmt.Fprintf(r.Stdout, "grelot: it waits for %s\n", tids(got.Task.WaitsFor))
	}
	if len(got.Woken) > 0 {
		names := make([]string, len(got.Woken))
		for i, w := range got.Woken {
			names[i] = "@" + safe(w.Name)
		}
		fmt.Fprintf(r.Stdout, "grelot: it wakes %s\n", strings.Join(names, ", "))
	}
	r.sayDeaf(got.Woken)
	for _, line := range got.Notes {
		fmt.Fprintln(r.Stdout, "grelot: "+safe(line))
	}
	return nil
}

// oneTask reads the task a command names.
func (r *run) oneTask(rest []string, usage string) (int, error) {
	if len(rest) == 1 {
		if id, ok := taskID(rest[0]); ok {
			return id, nil
		}
	}
	return 0, usagef(r.verb, "name one task: grelot task %s", usage)
}

func (r *run) taskAct(ctx context.Context, args []string, verb string, body any) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	id, err := r.oneTask(rest, verb+" T31")
	if err != nil {
		return err
	}
	done := map[string]string{"take": "is yours", free: "is free for others"}[verb]
	return r.taskCall(ctx, http.MethodPost, fmt.Sprintf("%s/%d/%s", tasksPath, id, verb), body, done)
}

func (r *run) taskTake(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	next := fs.Bool("next", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if !*next {
		return r.taskAct(ctx, rest, "take", nil)
	}
	body := map[string]string{}
	switch {
	case len(rest) > 1:
		return usagef(r.verb, "name one path at most: grelot task take --next [<path>]")
	case len(rest) == 1:
		if body[pathParam], err = r.place(ctx, rest[0]); err != nil {
			return err
		}
	}
	return r.taskCall(ctx, http.MethodPost, tasksPath+"/take-next", body, "is yours")
}

func (r *run) taskGive(ctx context.Context, args []string) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return usagef(r.verb, "name the task and who gets it: grelot task give T31 '@name', or '@user' for the person")
	}
	id, err := r.oneTask(rest[:1], "give T31 '@name'")
	if err != nil {
		return err
	}
	to := strings.TrimPrefix(rest[1], "@")
	return r.taskCall(ctx, http.MethodPost, fmt.Sprintf("%s/%d/give", tasksPath, id), map[string]string{"to": to}, "is @"+safe(to)+"'s now")
}

func (r *run) taskEnd(ctx context.Context, args []string, dropped bool) error {
	fs := flags(r.verb)
	note := fs.String("note", "", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	verb, done := "done", "is done"
	if dropped {
		verb, done = "drop", "is dropped"
	}
	id, err := r.oneTask(rest, verb+" T31 [--note \"<text>\"]")
	if err != nil {
		return err
	}
	return r.taskCall(ctx, http.MethodPost, fmt.Sprintf("%s/%d/end", tasksPath, id), map[string]any{"dropped": dropped, "note": *note}, done)
}

func (r *run) taskChange(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	var needs needsFlag
	fs.Var(&needs, "needs", "")
	title := fs.String("title", "", "")
	again := fs.String("again", "", "")
	work := fs.Bool(open, false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	id, err := r.oneTask(rest, "change T31 [--title \"<title>\"] [--needs T1,T2|none] [--again 2027-01-31] [--open]; a new text on stdin")
	if err != nil {
		return err
	}
	body := map[string]any{}
	if *title != "" {
		body["title"] = *title
	}
	if needs.set {
		body["needs"] = needs.ids
	}
	if *again != "" {
		if body["again"], err = day(*again); err != nil {
			return usagef(r.verb, "%v", err)
		}
	}
	if *work {
		body[open] = true
	}
	text, err := r.optionalText()
	if err != nil {
		return err
	}
	if text != "" {
		body["text"] = text
	}
	return r.taskCall(ctx, http.MethodPut, fmt.Sprintf("%s/%d", tasksPath, id), body, "is changed")
}

func (r *run) taskShow(ctx context.Context, args []string) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	id, err := r.oneTask(rest, "show T31")
	if err != nil {
		return err
	}
	var got client.TaskWhole
	if err := r.ask(ctx, &client.Request{Method: http.MethodGet, Path: fmt.Sprintf("%s/%d", tasksPath, id)}, &got); err != nil {
		return err
	}
	writeTask(r.Stdout, &got, r.now())
	return nil
}

func writeTask(w io.Writer, got *client.TaskWhole, now time.Time) {
	t := &got.Task
	fmt.Fprintf(w, "%s · %s · on %s · opened by @%s, %s%s\n", tid(t.ID), standing(t, now), safe(t.Path), safe(t.OpenedBy), stamp(t.Opened), dataLabel)
	fmt.Fprintf(w, "  title: %s\n", safe(t.Title))
	if t.Closed != nil {
		fmt.Fprintf(w, "  %s by @%s, %s: %s\n", t.State, safe(t.ClosedBy), stamp(*t.Closed), safe(t.Note))
	}
	writeChain(w, "needs", got.Needs)
	writeChain(w, "needed by", got.NeededBy)
	writeText(w, t.Text, "")
	fmt.Fprintf(w, "  write about it: grelot reply %s", tid(t.ID))
	if t.Message != 0 {
		fmt.Fprintf(w, " · what was said: grelot show %d", t.Message)
	}
	fmt.Fprintln(w)
}

func writeChain(w io.Writer, what string, links []client.TaskLink) {
	if len(links) == 0 {
		return
	}
	fmt.Fprintf(w, "  %s:\n", what)
	for _, l := range links {
		state := l.State
		if l.Owner != "" {
			state = owner(l.Owner)
		}
		fmt.Fprintf(w, "    %s%s %s · %s\n", strings.Repeat("  ", l.Depth-1), tid(l.ID), state, safe(l.Title))
	}
}

// workLine is what a session should know of the tasks when it starts, "" for
// nothing.
func workLine(work *client.Work) string {
	if work == nil {
		return ""
	}
	var parts []string
	for i := range work.Mine {
		t := &work.Mine[i]
		s := "you own " + tid(t.ID)
		if len(t.WaitsFor) > 0 {
			s += " (waits for " + tids(t.WaitsFor) + ")"
		}
		parts = append(parts, s)
	}
	if work.Ready > 0 {
		parts = append(parts, fmt.Sprintf("%d ready in your paths", work.Ready))
	}
	if work.Again > 0 {
		parts = append(parts, fmt.Sprintf("%d %s to look at again", work.Again, plural(work.Again, "draft")))
	}
	if len(parts) == 0 {
		return ""
	}
	return "grelot: tasks: " + strings.Join(parts, ", ") + ": run grelot tasks\n"
}
