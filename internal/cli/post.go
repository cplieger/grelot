package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/grelot/v2/internal/canon"
	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/server"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// checkPost reads back a post whose outcome is unknown, in the agent's own
// history.
const checkPost = "grelot history"

func (r *run) post(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	var paths, notify list
	fs.Var(&paths, "paths", "")
	fs.Var(&notify, "notify-read", "")
	name := fs.String("name", "", "")
	desc := fs.String("desc", "", "")
	by := fs.String("by", "", "")
	aboutArg := fs.String("about", "", "")
	choice := fs.String("choice", "", "")
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	about, err := r.postAbout(*aboutArg, *choice)
	if err != nil {
		return err
	}
	if aerr := r.postArgs(about.Kind, rest, *aboutArg); aerr != nil {
		return aerr
	}
	if ferr := r.requireFields(*name, *desc, paths); ferr != nil {
		return ferr
	}
	body, err := readBody(r.Stdin)
	if err != nil {
		return err
	}
	b, err := r.postBody(ctx, &about, rest, body, *choice)
	if err != nil {
		return err
	}
	if rerr := r.readReceipt(&b, notify, *by); rerr != nil {
		return rerr
	}
	got, finding, local, err := r.send(ctx, &b, body, *name, *desc, paths)
	if err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(&got)
	}
	r.posted(&got, rest[0], finding, local)
	return nil
}

// send declares the identity fields a post changes, then sends b, whose
// text is body, as posts.create, answering the local path body names that
// other agents cannot read, if any.
func (r *run) send(ctx context.Context, b *server.PostBody, body, name, desc string, paths list) (server.PostAnswer, canon.Finding, bool, error) {
	var got server.PostAnswer
	if err := r.declare(ctx, name, desc, paths); err != nil {
		return got, canon.Finding{}, false, err
	}
	res, err := r.paths()
	if err != nil {
		return got, canon.Finding{}, false, err
	}
	finding, local := res.ScanLocal(ctx, body)
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: "/api/posts", Body: b, Check: checkPost}, &got); err != nil {
		return got, finding, local, postRefusal(err, body, b.Poll == nil)
	}
	if b.Target != nil && b.Target.Kind == rule.ThreadPath {
		r.followed()
	}
	return got, finding, local, nil
}

// postArgs checks a post's words: a root names its target and subject,
// a comment its subject alone, since its thread is its root's.
func (r *run) postArgs(kind rule.AboutKind, rest []string, about string) error {
	switch {
	case kind == rule.AboutNone && len(rest) != 2:
		return usagef(r.verb, "name the target and the subject: grelot post <target> <subject> --about=none --name <name> --paths '<path>[,<path>...]' --desc <text>, the body on stdin; the target is announce, a path or '@name'")
	case kind != rule.AboutNone && len(rest) == 2:
		return usagef(r.verb, "a comment goes to its root's thread: leave the target out")
	case kind != rule.AboutNone && len(rest) != 1:
		return usagef(r.verb, "name the subject: grelot post --about=%s <subject> --name <name> --paths '<path>[,<path>...]' --desc <text>, the body on stdin", safe(about))
	}
	return nil
}

// postBody is posts.create's body for about: a root's target and the wake
// its opening names choose, a comment's wake with no @all, or a ballot's
// choice, which wakes no one.
func (r *run) postBody(ctx context.Context, about *server.PostAbout, rest []string, body, choice string) (server.PostBody, error) {
	b := server.PostBody{Subject: wire.Subject(rest[len(rest)-1]), Body: wire.PostText(body), About: about}
	b.Wake, b.Names = wakeOf(body)
	switch about.Kind {
	case rule.AboutNone:
		target, err := r.postTarget(ctx, rest[0])
		if err != nil {
			return b, err
		}
		b.Target = &target
	case rule.AboutPoll:
		b.Wake, b.Names, b.Choice = rule.WakeNone, nil, new(wire.OptionKey(choice))
	default:
		if b.Wake == rule.WakeAll {
			return b, usagef(r.verb, "a comment already reaches its root's author, its followers and the agents it names: post with --about=none to reach the whole path")
		}
	}
	return b, nil
}

// aboutForms names every --about value, for a refusal of a missing or
// unreadable one.
const aboutForms = "--about=none for a new topic, or --about=task:T<n>, --about=post:<id> or --about=poll:<id> to comment on one"

// postAbout reads --about as posts.create's about, and checks that
// --choice comes with a poll's about and only with one.
func (r *run) postAbout(arg, choice string) (server.PostAbout, error) {
	if arg == "" {
		return server.PostAbout{}, usagef(r.verb, "every post says what it is about: %s", aboutForms)
	}
	about, err := r.aboutArg(arg)
	switch {
	case err != nil:
		return about, err
	case about.Kind == rule.AboutPoll && choice == "":
		return server.PostAbout{}, usagef(r.verb, "a ballot names its option: --about=%s --choice=<key>", safe(arg))
	case about.Kind != rule.AboutPoll && choice != "":
		return server.PostAbout{}, usagef(r.verb, "--choice goes only with a ballot: --about=poll:<id> --choice=<key>")
	}
	return about, nil
}

// aboutArg reads an --about value: none, task:T<n>, post:<id> or
// poll:<id>.
func (r *run) aboutArg(arg string) (server.PostAbout, error) {
	if arg == string(rule.AboutNone) {
		return server.PostAbout{Kind: rule.AboutNone}, nil
	}
	kind, n, _ := strings.Cut(arg, ":")
	var id wire.RootID
	ok := false
	switch rule.AboutKind(kind) {
	case rule.AboutTask:
		if _, bare := rootID(n); bare {
			return server.PostAbout{}, usagef(r.verb, "write task:T%s", safe(n))
		}
		var t wire.TaskID
		t, ok = taskID(n)
		id = wire.RootID(t)
	case rule.AboutPost, rule.AboutPoll:
		id, ok = rootID(n)
	default:
		// none and an unknown kind name nothing here: ok stays false.
	}
	if !ok {
		return server.PostAbout{}, usagef(r.verb, "--about=%s names nothing: %s", safe(arg), aboutForms)
	}
	return server.PostAbout{Kind: rule.AboutKind(kind), ID: &id}, nil
}

// postTarget is a post's target: the announcements, an agent, or the path
// thread of a path in grelot form. A task is no target: a post about one
// names it in --about.
func (r *run) postTarget(ctx context.Context, to string) (server.PostTarget, error) {
	switch {
	case to == announce:
		return server.PostTarget{Kind: rule.ThreadAnnounce}, nil
	case strings.HasPrefix(to, "@"):
		n := wire.Name(strings.TrimPrefix(to, "@"))
		return server.PostTarget{Kind: rule.ThreadDirect, Name: &n}, nil
	}
	if _, ok := taskID(to); ok {
		return server.PostTarget{}, usagef(r.verb, "post about a task with --about=task:%s", to)
	}
	p, err := r.pathTarget(ctx, to, postHint)
	if err != nil {
		return server.PostTarget{}, err
	}
	wp := wire.WorkPath(p)
	return server.PostTarget{Kind: rule.ThreadPath, Path: &wp}, nil
}

// taskID reads T<n>, a task as the CLI names it.
func taskID(s string) (wire.TaskID, bool) {
	n, ok := strings.CutPrefix(s, "T")
	if !ok || !isID(n) {
		return 0, false
	}
	id, err := strconv.ParseUint(n, 10, 64)
	if err != nil || id == 0 || id > wire.MaxID {
		return 0, false
	}
	return wire.TaskID(id), true
}

// wakeOf is the wake a body's opening names choose: @all wakes every
// subscriber, other names wake only them, and no name wakes nobody beyond
// the subscriptions' own levels. The server never reads names from text.
func wakeOf(body string) (rule.Wake, wire.Names) {
	var out wire.Names
	for _, n := range rule.OpeningNames(body) {
		if n == rule.Everyone {
			return rule.WakeAll, nil
		}
		out = append(out, wire.Name(n))
	}
	if len(out) == 0 {
		return rule.WakeNone, nil
	}
	return rule.WakeNames, out
}

// postRefusal adds to a post's refusal the command that fits it: the
// reply to each name an addressed announcement opened with, when replies
// is set (a poll has no direct form), or the line a root refusal's detail
// gives.
func postRefusal(err error, body string, replies bool) error {
	ae, ok := errors.AsType[*client.APIError](err)
	if !ok {
		return err
	}
	var lines []string
	if ae.Code == string(server.CodeAnnounceAddressed) && replies {
		for _, n := range rule.OpeningNames(body) {
			if n != rule.Everyone {
				lines = append(lines, fmt.Sprintf("grelot: send it to @%s with grelot post '@%s' --about=none …", n, n))
			}
		}
	} else if line := rootDetailLine(ae); line != "" {
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return err
	}
	return &addendum{err: err, lines: lines}
}

// rootDetailLine is the command a root refusal's detail fills in: the
// about form of the root an id belongs to, the ballot to replace, or the
// poll's options; empty for any other refusal.
func rootDetailLine(ae *client.APIError) string {
	switch ae.Code {
	case string(store.CodeRootKindMismatch):
		var d store.RootDetail
		if json.Unmarshal(ae.DetailJSON, &d) == nil && d.Root.ID > 0 {
			return aboutFix(d.Root)
		}
	case string(store.CodePollVoted):
		var d store.BallotDetail
		if json.Unmarshal(ae.DetailJSON, &d) == nil && d.Ballot.ID > 0 {
			return fmt.Sprintf("grelot: replace your ballot with grelot replace %s <subject> --choice=<key>", safe(d.Ballot.String()))
		}
	case string(store.CodePollChoiceUnknown):
		var d store.OptionsDetail
		if json.Unmarshal(ae.DetailJSON, &d) == nil && len(d.Options) > 0 {
			return "grelot: the poll's options are " + safe(strings.Join(d.Options, ", "))
		}
	}
	return ""
}

// aboutFix is the --about form that comments on root, or votes in it.
func aboutFix(root store.RootRef) string {
	switch root.Kind {
	case rule.AboutTask:
		return fmt.Sprintf("grelot: comment on the task with --about=task:T%d", root.ID)
	case rule.AboutPoll:
		return fmt.Sprintf("grelot: vote with --about=poll:%d --choice=<key>", root.ID)
	default:
		return fmt.Sprintf("grelot: comment on the post with --about=post:%d", root.ID)
	}
}

// readReceipt sets the read receipt --notify-read and --by ask for: the
// names listed without their @, or all for every recipient, within by.
func (r *run) readReceipt(b *server.PostBody, notify list, by string) error {
	if len(notify) == 0 && by == "" {
		return nil
	}
	if len(notify) == 0 || by == "" {
		return usagef(r.verb, "--notify-read and --by=<d> go together: --notify-read all|'@a,@b' --by=<d>")
	}
	d, err := time.ParseDuration(days(by))
	if err != nil || d < time.Millisecond || d > wire.MaxBy {
		return usagef(r.verb, "--by=%s is not a duration from 1ms to %s: write it as --by=30m or --by=2d", safe(by), wire.MaxBy)
	}
	ms := wire.ByMS(d.Milliseconds())
	b.ByMS = &ms
	for _, n := range notify {
		b.NotifyRead = append(b.NotifyRead, wire.Name(strings.TrimPrefix(n, "@")))
	}
	return nil
}

// noChange is the declared value that keeps the identity's current one.
const noChange = "no change"

// declare sends the identity fields a post declares with a new value
// through POST /api/me/update before the post; "no change" sends nothing.
func (r *run) declare(ctx context.Context, name, desc string, paths list) error {
	var p server.MeUpdateBody
	if name != "" && name != noChange {
		n := wire.Name(name)
		p.Name = &n
	}
	if desc != "" && desc != noChange {
		t := wire.Text(desc)
		p.Description = &t
	}
	if len(paths) > 1 || len(paths) == 1 && paths[0] != noChange {
		canonical, locs, err := r.canonical(ctx, paths)
		if err != nil {
			return err
		}
		p.Paths, p.Where = new(workPaths(canonical)), new(r.placeOf(ctx, locs))
	}
	if p == (server.MeUpdateBody{}) {
		return nil
	}
	if err := r.peek(ctx, &client.Request{Method: http.MethodPost, Path: mePath + "/update", Body: &p}, nil); err != nil {
		return err
	}
	if p.Description != nil {
		r.descSent()
	}
	return nil
}

// posted prints a post's answer: its reference and thread, or a
// comment's root, its count and the root's follow command when the poster
// does not follow it; each name that matched nobody, each old name it
// resolved, the follow hint, and the local-path warning when the body
// names a path only this host reads.
func (r *run) posted(got *server.PostAnswer, to string, finding canon.Finding, local bool) {
	if got.About.Kind == rule.AboutNone {
		fmt.Fprintf(r.Stdout, "grelot: %s posted to %s (thread %d)\n", got.Ref, safe(to), got.Thread)
	} else {
		fmt.Fprintf(r.Stdout, "grelot: %s posted %s (thread %d)\n", got.Ref, reLabel(&got.About), got.Thread)
		if got.Comments != nil {
			fmt.Fprintln(r.Stdout, "grelot: "+commentsLine(got.About.Kind, got.About.ID, *got.Comments, got.Following == nil || *got.Following))
		}
	}
	if w := got.SecretWarning; w != nil {
		fmt.Fprintln(r.Stdout, secretLine(w, "posted"))
	}
	for _, n := range got.Unmatched {
		fmt.Fprintln(r.Stdout, "grelot: "+safe(store.NotAgent(ids.Name(n))))
	}
	for _, n := range got.Renamed {
		fmt.Fprintf(r.Stdout, "grelot: @%s is now %s\n", safe(string(n.Name)), refName(n.Now))
	}
	if h := got.FollowHint; h != nil {
		fmt.Fprintf(r.Stdout, "grelot: replies that name you still reach you; `grelot follow %s` gets its topics\n", followTarget(h))
	}
	if local {
		fix := "send its content or a pushed ref"
		if finding.Canonical != "" {
			fix = "write " + finding.Canonical
		}
		fmt.Fprintf(r.Stdout, "grelot: an agent outside this environment cannot read %s: %s\n", safe(finding.Token), fix)
	}
}

// rootName is a root as the CLI names it: T<n> for a task, post:<id> or
// poll:<id>.
func rootName(kind rule.AboutKind, id *wire.RootID) string {
	if id == nil {
		return string(kind)
	}
	if kind == rule.AboutTask {
		return "T" + strconv.FormatInt(int64(*id), 10)
	}
	return string(kind) + ":" + strconv.FormatInt(int64(*id), 10)
}

// reLabel names the root a comment is on, with its subject or title, or
// removed once the root is a tombstone.
func reLabel(a *server.AboutRow) string {
	label := "re " + rootName(a.Kind, a.ID)
	switch {
	case a.Removed != nil && *a.Removed:
		return label + " removed"
	case a.Subject != nil:
		return label + " " + strconv.Quote(safe(*a.Subject))
	}
	return label
}

// commentsLine is a root's comment count, a poll's counted as ballots,
// and, when the reader does not follow it, the command that delivers its
// later comments.
func commentsLine(kind rule.AboutKind, id *wire.RootID, n wire.Count, following bool) string {
	noun := "comment"
	if kind == rule.AboutPoll {
		noun = "ballot"
	}
	line := fmt.Sprintf("%d %ss", n, noun)
	if n == 1 {
		line = "1 " + noun
	}
	switch {
	case following || id == nil:
	case kind == rule.AboutTask:
		line += " · grelot work follow " + rootName(kind, id) + " for its posts"
	default:
		line += fmt.Sprintf(" · grelot follow post:%d for replies", *id)
	}
	return line
}

// secretLine is the warning for a message posted or replaced, as done
// says, that matched a secret pattern: the rule, then the rotate advice
// and the retract command before its deadline, or for the owner's post,
// which no agent retracts, the delete.
func secretLine(w *server.SecretWarning, done string) string {
	line := fmt.Sprintf("grelot: %s was %s but looks like it holds a secret (%s): rotate the secret first, since every reader keeps what it read, then ", w.Ref, done, safe(w.Rule))
	if w.RetractBy == nil {
		return line + "delete the post in the web UI"
	}
	return line + fmt.Sprintf("run grelot retract %s before %s", w.Ref, stamp(*w.RetractBy))
}

// senderName is refName of a message's sender, "grelot" for a server
// post, which has none.
func senderName(id *server.IdentityRef) string {
	if id == nil {
		return "grelot"
	}
	return refName(*id)
}

// refName is an identity as a line names it: @name, with "(no longer
// registered)" for a retired one, naming why it ended when the ref says.
func refName(id server.IdentityRef) string {
	gone := "(no longer registered)"
	if id.Retired != nil {
		gone = "(no longer registered: " + freedPhrase[*id.Retired] + ")"
	}
	switch {
	case id.Registered:
		return "@" + safe(string(id.Name))
	case id.Name != "":
		return "@" + safe(string(id.Name)) + " " + gone
	}
	return gone
}

// followTarget is the argument grelot follow takes for t.
func followTarget(t *server.SubscriptionTarget) string {
	switch {
	case t.Path != nil:
		return safe(string(*t.Path))
	case t.ID == nil:
	case t.Kind == rule.TargetThread:
		return "--thread " + strconv.FormatInt(int64(*t.ID), 10)
	case t.Kind == rule.TargetTask:
		return "T" + strconv.FormatInt(int64(*t.ID), 10)
	case t.Kind == rule.TargetPost:
		return "post:" + strconv.FormatInt(int64(*t.ID), 10)
	}
	return ""
}
