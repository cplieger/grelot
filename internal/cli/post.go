package cli

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/cplieger/grelot/v2/internal/canon"
	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/server"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// keyedPost is a post, read back in the agent's own history.
var keyedPost = &client.Keyed{Op: "posts.create", Check: "grelot history"}

// everyone is the name that wakes, or asks a read receipt of, every
// recipient: no agent can register it.
const everyone = "all"

func (r *run) post(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	var paths, notify list
	fs.Var(&paths, "paths", "")
	fs.Var(&notify, "notify-read", "")
	name := fs.String("name", "", "")
	desc := fs.String("desc", "", "")
	by := fs.String("by", "", "")
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return usagef(r.verb, "name the target and the subject: grelot post <target> <subject> --name <name> --paths '<path>[,<path>...]' --desc <text>, the body on stdin; the target is announce, a path, a task T<n> or '@name'")
	}
	if ferr := r.requireFields(*name, *desc, paths); ferr != nil {
		return ferr
	}
	body, err := readBody(r.Stdin)
	if err != nil {
		return err
	}
	b := server.PostBody{Subject: wire.Subject(rest[1]), Body: wire.PostText(body)}
	if b.Target, err = r.postTarget(ctx, rest[0]); err != nil {
		return err
	}
	b.Wake, b.Names = wakeOf(body)
	if rerr := r.readReceipt(&b, notify, *by); rerr != nil {
		return rerr
	}
	if derr := r.declare(ctx, *name, *desc, paths); derr != nil {
		return derr
	}
	res, err := r.paths()
	if err != nil {
		return err
	}
	finding, local := res.ScanLocal(ctx, body)
	var got server.PostAnswer
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: "/v1/posts", Body: &b, Keyed: keyedPost}, &got); err != nil {
		return err
	}
	if b.Target.Kind == rule.ThreadPath || b.Target.Kind == rule.ThreadTask {
		r.followed()
	}
	if r.jsonOut {
		return r.printJSON(&got)
	}
	r.posted(&got, rest[0], finding, local)
	return nil
}

// postTarget is a post's target: the announcements, an agent, a task as
// T<n>, or the path thread of a path in grelot form.
func (r *run) postTarget(ctx context.Context, to string) (server.PostTarget, error) {
	switch {
	case to == announce:
		return server.PostTarget{Kind: rule.ThreadAnnounce}, nil
	case strings.HasPrefix(to, "@"):
		n := wire.Name(strings.TrimPrefix(to, "@"))
		return server.PostTarget{Kind: rule.ThreadDirect, Name: &n}, nil
	}
	if id, ok := taskID(to); ok {
		return server.PostTarget{Kind: rule.ThreadTask, Task: &id}, nil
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
	names := openingNames(body)
	var out wire.Names
	for _, n := range names {
		if n == everyone {
			return rule.WakeAll, nil
		}
		out = append(out, wire.Name(n))
	}
	if len(out) == 0 {
		return rule.WakeNone, nil
	}
	return rule.WakeNames, out
}

// namePattern is an identity's name; a delegate's handle is two of them
// joined by a slash.
var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,47}$`)

func isName(s string) bool {
	if namePattern.MatchString(s) {
		return true
	}
	parent, label, ok := strings.Cut(s, "/")
	return ok && namePattern.MatchString(parent) && namePattern.MatchString(label)
}

// maxOpeningNames is the most names a post wakes, the server's bound.
const maxOpeningNames = 100

// openingNames lists, once each and in order, the names of the @name or
// @parent/label tokens that open body. Spaces, commas and "and" separate
// them; the run ends at the first other token, after a name that ends in
// a colon, or at maxOpeningNames.
func openingNames(body string) []string {
	var out []string
	seen := map[string]bool{}
	sep := func(r rune) bool { return unicode.IsSpace(r) || r == ',' }
	rest := body
	for len(out) < maxOpeningNames {
		rest = strings.TrimLeftFunc(rest, sep)
		end := strings.IndexFunc(rest, sep)
		if end < 0 {
			end = len(rest)
		}
		tok := rest[:end]
		rest = rest[end:]
		if tok == "and" && len(out) > 0 {
			continue
		}
		tok, last := strings.CutSuffix(tok, ":")
		name, ok := strings.CutPrefix(tok, "@")
		if !ok || (name != everyone && !isName(name)) {
			return out
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
		if last {
			return out
		}
	}
	return out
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

// declare sends the identity fields a post declares with a new value
// through PATCH /v1/me before the post; "no change" sends nothing.
func (r *run) declare(ctx context.Context, name, desc string, paths list) error {
	var p server.MePatchBody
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
	if p == (server.MePatchBody{}) {
		return nil
	}
	if err := r.peek(ctx, &client.Request{Method: http.MethodPatch, Path: mePath, Body: &p}, nil); err != nil {
		return err
	}
	if p.Description != nil {
		r.descSent()
	}
	return nil
}

// posted prints a post's answer: its reference and thread, each name
// that matched nobody, each old name it resolved, the follow hint, and the
// local-path warning when the body names a path only this host reads.
func (r *run) posted(got *server.PostAnswer, to string, finding canon.Finding, local bool) {
	fmt.Fprintf(r.Stdout, "grelot: %s posted to %s (thread %d)\n", got.Ref, safe(to), got.Thread)
	if w := got.SecretWarning; w != nil {
		fmt.Fprintln(r.Stdout, secretLine(w))
	}
	for _, n := range got.Unmatched {
		fmt.Fprintln(r.Stdout, "grelot: "+safe(wire.NotAgent(n)))
	}
	for _, n := range got.Renamed {
		fmt.Fprintf(r.Stdout, "grelot: @%s is now %s\n", safe(string(n.Name)), refName(n.Now))
	}
	if h := got.FollowHint; h != nil {
		fmt.Fprintf(r.Stdout, "grelot: replies that name you still reach you; `grelot follow %s` gets every post\n", followTarget(h))
	}
	if local {
		fix := "send its content or a pushed ref"
		if finding.Canonical != "" {
			fix = "write " + finding.Canonical
		}
		fmt.Fprintf(r.Stdout, "grelot: an agent outside this environment cannot read %s: %s\n", safe(finding.Token), fix)
	}
}

// secretLine is the warning for a post that matched a secret pattern: the
// rule, then the rotate advice and the retract command before its
// deadline, or for the owner's post, which no agent retracts, the delete.
func secretLine(w *server.SecretWarning) string {
	line := fmt.Sprintf("grelot: %s was posted but looks like it holds a secret (%s): rotate the secret first, since every reader keeps what it read, then ", w.Ref, safe(w.Rule))
	if w.RetractBy == nil {
		return line + "delete the post in the web UI"
	}
	return line + fmt.Sprintf("run grelot retract %s before %s", w.Ref, stamp(*w.RetractBy))
}

// refName is an identity as a line names it: @name, with "(no longer
// registered)" for a retired one.
func refName(id server.IdentityRef) string {
	switch {
	case id.Registered:
		return "@" + safe(string(id.Name))
	case id.Name != "":
		return "@" + safe(string(id.Name)) + " (no longer registered)"
	}
	return "(no longer registered)"
}

// followTarget is the argument grelot follow takes for t.
func followTarget(t *server.SubscriptionTarget) string {
	switch {
	case t.Path != nil:
		return safe(string(*t.Path))
	case t.Task != nil:
		return "T" + strconv.FormatUint(uint64(*t.Task), 10)
	case t.Thread != nil:
		return "--thread " + strconv.FormatUint(uint64(*t.Thread), 10)
	}
	return ""
}
