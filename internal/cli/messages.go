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

	"github.com/cplieger/grelot/internal/canon"
	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/protopath"
)

// maxBody is the largest message body the server takes.
const maxBody = 64 << 10

// announce is the target word of an announcement, and the scope word of a
// delegate allowed to post one.
const announce = "announce"

// postBody is POST /v1/posts's body; To is announce or a *postTo.
type postBody struct {
	To         any           `json:"to"`
	NotifyRead any           `json:"notify_read,omitempty"`
	Where      *client.Where `json:"where,omitempty"`
	Subject    string        `json:"subject"`
	Body       string        `json:"body"`
	By         string        `json:"by,omitempty"`
	Identity   postIdentity  `json:"identity"`
}

// postTo is a post's thread other than the announcements.
type postTo struct {
	Path  string `json:"path,omitempty"`
	Agent string `json:"agent,omitempty"`
}

type postIdentity struct {
	Name        string   `json:"name,omitempty"`
	Description string   `json:"description"`
	Paths       []string `json:"paths,omitempty"`
}

func (r *run) post(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	var paths, notify list
	fs.Var(&paths, "paths", "")
	fs.Var(&notify, "notify-read", "")
	name := fs.String("name", "", "")
	desc := fs.String("desc", "", "")
	by := fs.String("by", "", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return usagef(r.verb, "name the target and the subject: grelot post <announce|path|'@name'> <subject> --name <name> --paths '<path>[,<path>...]' --desc <text>, the body on stdin")
	}
	if ferr := r.requireFields(*name, *desc, paths); ferr != nil {
		return ferr
	}
	body, err := readBody(r.Stdin)
	if err != nil {
		return err
	}
	req := postBody{Subject: rest[1], Body: body, By: *by, Identity: postIdentity{Name: *name, Description: *desc}}
	if req.To, err = r.target(ctx, rest[0]); err != nil {
		return err
	}
	if len(notify) > 0 {
		req.NotifyRead = notifyRead(notify)
	}
	if perr := r.postPaths(ctx, &req, paths); perr != nil {
		return perr
	}
	res, err := r.paths()
	if err != nil {
		return err
	}
	finding, local := res.ScanLocal(ctx, body)
	var got client.Posted
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: "/v1/posts", Body: req}, &got); err != nil {
		return unknownOutcome(err)
	}
	if *desc != noChange {
		r.descSent()
	}
	thread := ""
	if to, ok := req.To.(*postTo); ok {
		thread = to.Path
	}
	r.posted(&got, rest[0], thread, finding, local)
	if strings.TrimSpace(body) == "" {
		fmt.Fprintln(r.Stdout, "grelot: no text came on stdin, so the message has only its subject; if it should have had one, post again with the text on stdin")
	}
	return nil
}

// postPaths sets a post's new paths in grelot form, with the where the
// server needs when they change.
func (r *run) postPaths(ctx context.Context, req *postBody, paths list) error {
	if len(paths) == 0 {
		return nil
	}
	canonical, locs, err := r.canonical(ctx, paths)
	if err != nil {
		return err
	}
	req.Identity.Paths = canonical
	if len(locs) > 0 {
		w := r.placeOf(ctx, locs)
		req.Where = &w
	}
	return nil
}

// posted prints a post's answer, and the local-path warning when a
// recipient outside the sender's environment cannot read the path. thread
// is the path of a path-thread post, empty for any other target.
func (r *run) posted(got *client.Posted, to, thread string, finding canon.Finding, local bool) {
	n := got.Recipients
	fmt.Fprintf(r.Stdout, "grelot: message %d posted to %s (thread %d): delivered to %d: %d same environment, %d other%s\n",
		got.Message, safe(to), got.Thread, n.Total, n.SameEnvironment, n.Other, wokenSplit(&n))
	if thread != "" && n.Total == 0 {
		history, naming := "", ""
		if w, ok := protopath.Word(safe(thread)); ok {
			history, naming = " (grelot history --path "+w+")", " and that command"
		}
		fmt.Fprintf(r.Stdout, "grelot: no other agent works in or follows %s yet, so nobody got this post now: "+
			"it stays in the thread's history while the thread lives, for anyone who follows later%s; "+
			"if one agent must act on it, send that agent a direct message naming message %d%s (grelot post '@<name>')\n",
			safe(thread), history, got.Message, naming)
	}
	if local && n.Other > 0 {
		fix := "send its content or a pushed ref"
		if finding.Canonical != "" {
			fix = "write " + finding.Canonical
		}
		fmt.Fprintf(r.Stdout, "grelot: %s cannot read %s: %s\n", recipients(n.Other), safe(finding.Token), fix)
	}
	for _, line := range got.Notices {
		fmt.Fprintln(r.Stdout, "grelot: "+safe(line))
	}
}

// wokenSplit is the "; 1 woken (@a), 4 quiet" tail of a path post's line,
// empty when every recipient was woken.
func wokenSplit(n *client.Recipients) string {
	if len(n.Woken) == 0 {
		if n.Quiet == 0 {
			return ""
		}
		return fmt.Sprintf("; 0 woken, %d quiet", n.Quiet)
	}
	names := make([]string, len(n.Woken))
	for i, name := range n.Woken {
		names[i] = "@" + safe(name)
	}
	return fmt.Sprintf("; %d woken (%s), %d quiet", len(n.Woken), strings.Join(names, ", "), n.Quiet)
}

func recipients(n int) string {
	if n == 1 {
		return "1 recipient"
	}
	return strconv.Itoa(n) + " recipients"
}

// requireFields refuses a post missing an identity field before it is
// sent. A delegate's name is its handle and its scope replaces paths, so
// it declares only its description.
func (r *run) requireFields(name, desc string, paths list) error {
	missing := []string{}
	if name == "" && r.handle == "" {
		missing = append(missing, "--name")
	}
	if len(paths) == 0 && r.handle == "" {
		missing = append(missing, "--paths")
	}
	if desc == "" {
		missing = append(missing, "--desc")
	}
	if len(missing) == 0 {
		return nil
	}
	return usagef(r.verb, "every post declares %s: pass a new value, or %q to keep it", strings.Join(missing, ", "), noChange)
}

func readBody(in io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(in, maxBody+1))
	if err != nil {
		return "", fmt.Errorf("grelot cannot read the body on stdin: %w", err)
	}
	if len(data) > maxBody {
		return "", errors.New("grelot: the body is over 64 KiB: shorten it, or post a pushed ref instead of the content; grelot post --help")
	}
	return string(data), nil
}

// target is a post's to: the announcements, an agent, or the path thread
// of a path in grelot form.
func (r *run) target(ctx context.Context, to string) (any, error) {
	switch {
	case to == announce:
		return announce, nil
	case strings.HasPrefix(to, "@"):
		return &postTo{Agent: strings.TrimPrefix(to, "@")}, nil
	}
	p, err := r.pathTarget(ctx, to, postHint)
	if err != nil {
		return nil, err
	}
	return &postTo{Path: p}, nil
}

// everyone is the --notify-read word for every recipient.
const everyone = "all"

// notifyRead is everyone, or the names listed without their @.
func notifyRead(names list) any {
	if len(names) == 1 && names[0] == everyone {
		return everyone
	}
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = strings.TrimPrefix(n, "@")
	}
	return out
}

// unknownOutcome reads a post's or reservation's timeout: no attempt of
// the call was answered in its budget, and the server may have done it.
// Running the command again sends a new key, so it would do it twice.
func unknownOutcome(err error) error {
	if ue, ok := errors.AsType[*client.UnreachableError](err); ok && ue.Timeout {
		return errors.New("grelot: the server did not answer in time, so the outcome is unknown: check grelot history --from '@me' or grelot reservations before you try again")
	}
	return err
}

func (r *run) inbox(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	limit := fs.Int("limit", 0, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usagef(r.verb, "unexpected %q: grelot inbox takes only --limit", rest[0])
	}
	q := url.Values{}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	r.again = r.inboxCommand()
	if *limit > 0 {
		r.again += " --limit=" + strconv.Itoa(*limit)
	}
	r.catchPipe()
	out := r.trackOutput()
	var page client.Inbox
	if err := r.call(ctx, &client.Request{Method: http.MethodGet, Path: "/v1/inbox", Query: q}, &page); err != nil {
		return err
	}
	return r.showPage(ctx, &page, out)
}

// hostShows is about how many characters of a command's output a host shows
// its agent. The server ends a page before it, but for one longer message.
const hostShows = 30_000

// showPage prints an inbox page to out, the command's tracked stdout, then
// acks up to its last seq, which marks what it printed read. A page it
// could not write whole is left unread, and any lost write fails it.
func (r *run) showPage(ctx context.Context, page *client.Inbox, out *firstErr) error {
	if len(page.Entries) == 0 {
		fmt.Fprintln(out, "grelot: no new messages")
		return out.lost()
	}
	var upto uint64
	var text strings.Builder
	for i := range page.Entries {
		writeEntry(&text, &page.Entries[i])
		upto = max(upto, page.Entries[i].Seq)
	}
	if n := len([]rune(text.String())); n > hostShows {
		fmt.Fprintf(out, "grelot: this page is %d characters long, and many hosts cut a command's output at about %d; if yours does, write the output of %s --last-read --full to a file and read that in parts\n",
			n, hostShows, r.command("history", r.self))
	}
	for line := range strings.Lines(text.String()) {
		fmt.Fprint(out, line)
	}
	if out.err != nil {
		return fmt.Errorf("the inbox page could not be written whole (%w), so nothing was marked read: run %s and read all of its output, never through head", out.err, r.again)
	}
	if err := r.ackPage(ctx, page, upto); err != nil {
		return err
	}
	return out.lost()
}

// ackPage acks page, written whole, up to upto and prints what is left or
// why the ack did not hold; it answers an error that fails the command.
func (r *run) ackPage(ctx context.Context, page *client.Inbox, upto uint64) error {
	acked, err := r.ack(ctx, upto, page.Token)
	ae, refused := errors.AsType[*client.APIError](err)
	refused = refused && ae.Upgrade != ""
	if err == nil || refused {
		client.NoteAck(r.ConfigDir, r.Version, refused)
	}
	switch {
	case err != nil && ctx.Err() != nil:
		return err
	case ae != nil && ae.Code == "page_identity":
		return err
	case ae != nil && page.Token != "" && ae.HTTP >= 400 && ae.HTTP < 500:
		return r.refusedAck(ae)
	case err != nil:
		fmt.Fprintln(r.Stdout, "grelot: the ack failed; this page may show again")
	case acked.Left.Total > 0:
		fmt.Fprintf(r.Stdout, "grelot: %d more unread: run %s\n", acked.Left.Total, r.inboxCommand())
	}
	return nil
}

// refusedAck is the command's error for a guarded ack the server refused:
// its reason, the upgrade it names, then a fresh read. A retried attempt
// may follow one that committed, so it never says nothing was marked read.
func (r *run) refusedAck(ae *client.APIError) error {
	lines := joinedError{errors.New("grelot: " + ae.Msg)}
	if ae.Upgrade != "" {
		lines = append(lines, errors.New("grelot: if that refusal names something you did not send, this client may be out of date: "+ae.Upgrade))
	}
	return append(lines, errors.New("grelot: the server refused this attempt. Read a fresh page to see what remains: run "+r.again))
}

// firstErr passes writes to w until one fails, then keeps that error and
// refuses the rest.
type firstErr struct {
	w   io.Writer
	err error
}

func (f *firstErr) Write(p []byte) (int, error) {
	if f.err != nil {
		return 0, f.err
	}
	n, err := f.w.Write(p)
	f.err = err
	return n, err
}

// lost is the command's error for a write f refused, nil when none was.
func (f *firstErr) lost() error {
	if f.err == nil {
		return nil
	}
	return fmt.Errorf("the inbox output could not be written: %w", f.err)
}

// ack sends POST /v1/inbox/ack as one keyed call, so the client's re-send
// of a failed attempt answers the first result. token is the page's, which
// the server checks names the identity the ack moves; it goes inside upto,
// which a server from before that check decodes as a number and so
// refuses. A page with no token, from such a server, sends a numeric upto.
func (r *run) ack(ctx context.Context, upto uint64, token string) (client.Acked, error) {
	var got client.Acked
	var body any = map[string]uint64{"upto": upto}
	if token != "" {
		body = map[string]map[string]any{"upto": {"seq": upto, "token": token}}
	}
	err := r.peek(ctx, &client.Request{Method: http.MethodPost, Path: "/v1/inbox/ack", Body: body}, &got)
	return got, err
}

func (r *run) history(ctx context.Context, args []string) error {
	q, err := r.historyQuery(ctx, args)
	if err != nil {
		return err
	}
	var got client.History
	if err := r.call(ctx, &client.Request{Method: http.MethodGet, Path: "/v1/history", Query: q}, &got); err != nil {
		return err
	}
	if len(got.Entries) == 0 {
		fmt.Fprintln(r.Stdout, "grelot: no messages match")
		return nil
	}
	for i := range got.Entries {
		writeEntry(r.Stdout, &got.Entries[i])
	}
	if q.Get("last_read") == "" && len(got.Entries) == historyLimit(q) {
		fmt.Fprintln(r.Stdout, olderLine(got.Entries))
	}
	return nil
}

// maxHistory is the most entries the server answers one history read with.
const maxHistory = 100

// olderLine says after a full page es, oldest first, that older messages may
// match, and the options that reach them. --until includes its time, so from
// a page of one moment it would only repeat the page.
func olderLine(es []client.Entry) string {
	var add []string
	if len(es) < maxHistory {
		add = append(add, fmt.Sprintf("--limit=<n> up to %d", maxHistory))
	}
	if oldest := es[0].Written; oldest.Before(es[len(es)-1].Written) {
		add = append(add, "--until="+oldest.UTC().Format(time.RFC3339Nano))
	}
	line := fmt.Sprintf("grelot: these are the newest %d, and there may be older ones", len(es))
	if len(add) > 0 {
		line += ": add " + strings.Join(add, ", or ")
	}
	return line
}

// historyLimit is how many entries at most the server answers q with, its
// default when q asks for none.
func historyLimit(q url.Values) int {
	if n, err := strconv.Atoi(q.Get("limit")); err == nil {
		return n
	}
	return 20
}

// historyQuery maps history's flags to GET /v1/history's parameters.
func (r *run) historyQuery(ctx context.Context, args []string) (url.Values, error) {
	fs := flags(r.verb)
	text := map[string]*string{
		"thread": fs.String("thread", "", ""), "with": fs.String("with", "", ""), "from": fs.String("from", "", ""),
		"since": fs.String("since", "", ""), "until": fs.String("until", "", ""), "grep": fs.String("grep", "", ""),
	}
	local := map[string]*string{pathParam: fs.String("path", "", "")}
	limit := fs.Int("limit", 0, "")
	set := map[string]*bool{"announce": fs.Bool("announce", false, ""), "full": fs.Bool("full", false, ""), "last_read": fs.Bool("last-read", false, "")}
	rest, err := parse(fs, args)
	if err != nil {
		return nil, err
	}
	if len(rest) > 0 {
		return nil, usagef(r.verb, "unexpected %q: grelot history takes only flags", rest[0])
	}
	q := url.Values{}
	for name, v := range text {
		if *v != "" {
			q.Set(name, *v)
		}
	}
	for _, name := range []string{"since", "until"} {
		if v := q.Get(name); v != "" {
			q.Set(name, days(v))
		}
	}
	for name, v := range set {
		if *v {
			q.Set(name, "1")
		}
	}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	return q, r.canonicalQuery(ctx, q, local)
}

// days writes a whole number of days, such as 2d, as hours, since a Go
// duration has no day unit; any other value goes as written.
func days(v string) string {
	n, ok := strings.CutSuffix(v, "d")
	if !ok {
		return v
	}
	d, err := strconv.Atoi(n)
	if err != nil || d < 0 || d > maxDays {
		return v
	}
	return strconv.Itoa(d*24) + "h"
}

// maxDays bounds a day count well past any message's retention.
const maxDays = 3650

// writeEntry prints one inbox or history entry, with the data label on
// its header line and the body quoted with "|".
func writeEntry(w io.Writer, e *client.Entry) {
	var head []string
	if e.Message != 0 {
		head = append(head, fmt.Sprintf("message %d", e.Message))
	}
	if e.Thread != 0 {
		head = append(head, fmt.Sprintf("thread %d", e.Thread))
	}
	kind := safe(e.Kind)
	if e.ThreadPath != "" {
		kind += " " + safe(e.ThreadPath)
	}
	head = append(head, kind)
	if e.From != "" {
		head = append(head, "from @"+safe(e.From)+origin(e.Host, e.Relation))
	}
	if e.Via != "" {
		head = append(head, "copy via @"+safe(e.Via))
	}
	at := e.PostedAt
	if at.IsZero() {
		at = e.Written
	}
	head = append(head, stamp(at))
	fmt.Fprintln(w, strings.Join(head, " · ")+labelFor(e.Relation))
	if e.Subject != "" {
		fmt.Fprintf(w, "  subject: %s\n", safe(e.Subject))
	}
	if e.Text != "" {
		fmt.Fprintf(w, "  %s\n", safe(e.Text))
	}
	if body := strings.TrimRight(strings.ReplaceAll(e.Body, "\r\n", "\n"), "\n"); body != "" {
		for line := range strings.SplitSeq(body, "\n") {
			if line = safe(line); strings.TrimSpace(line) == "" {
				fmt.Fprintln(w, "  |")
				continue
			}
			fmt.Fprintf(w, "  | %s\n", line)
		}
	}
	if e.Truncated {
		fmt.Fprintf(w, "  (first line only: add --full for the whole body)\n")
	}
}

// origin is " (<host> · <relation>)", or "" when the server named neither.
func origin(host, relation string) string {
	var parts []string
	if host != "" {
		parts = append(parts, safe(host))
	}
	if relation != "" {
		parts = append(parts, safe(relation))
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, " · ") + ")"
}

func (r *run) receipts(ctx context.Context, args []string) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	if len(rest) != 1 || !isID(rest[0]) {
		return usagef(r.verb, "name one message id: grelot receipts <message id>, the id grelot post, inbox and history print")
	}
	var got client.Receipts
	if err := r.call(ctx, &client.Request{Method: http.MethodGet, Path: "/v1/messages/" + rest[0] + "/receipts"}, &got); err != nil {
		return err
	}
	fmt.Fprintf(r.Stdout, "message %d · %s · posted %s · subject: %s%s\n", got.Message, safe(got.Kind), stamp(got.PostedAt), safe(got.Subject), dataLabel)
	count := map[string]int{}
	for i := range got.Recipients {
		v := &got.Recipients[i]
		count[v.State]++
		state := safe(v.State)
		if v.State == client.ReceiptRead {
			state = "read at " + stamp(v.ReadAt)
		}
		fmt.Fprintf(r.Stdout, "  @%s%s · %s\n", safe(v.Name), origin(v.Host, v.Relation), state)
	}
	fmt.Fprintf(r.Stdout, "grelot: %d of %d have read; %d unread, %d dormant, %d retired\n", count[client.ReceiptRead],
		len(got.Recipients), count[client.ReceiptUnread], count[client.ReceiptDormant], count[client.ReceiptRetired])
	if got.RegisteredSince > 0 {
		fmt.Fprintf(r.Stdout, "grelot: %d identities registered since the post and never received it\n", got.RegisteredSince)
	}
	return nil
}

func (r *run) threads(ctx context.Context, args []string) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	if len(rest) > 1 {
		return usagef(r.verb, "name at most one path: grelot threads [<path>]")
	}
	q := url.Values{}
	if len(rest) == 1 {
		p, perr := r.pathTarget(ctx, rest[0], threadHint)
		if perr != nil {
			return perr
		}
		q.Set(pathParam, p)
	}
	var got client.Threads
	if err := r.call(ctx, &client.Request{Method: http.MethodGet, Path: "/v1/threads", Query: q}, &got); err != nil {
		return err
	}
	if len(got.Threads) == 0 {
		fmt.Fprintln(r.Stdout, "grelot: no live path thread")
		return nil
	}
	for _, t := range got.Threads {
		fmt.Fprintf(r.Stdout, "thread %d · %s · until %s%s\n", t.ID, safe(t.Path), stamp(t.Expires), dataLabel)
	}
	return nil
}

func (r *run) follow(ctx context.Context, args []string) error {
	return r.following(ctx, args, http.MethodPut, "following")
}

func (r *run) unfollow(ctx context.Context, args []string) error {
	return r.following(ctx, args, http.MethodDelete, "no longer following")
}

func (r *run) following(ctx context.Context, args []string, method, done string) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usagef(r.verb, "name one path: grelot %s <path>", r.verb)
	}
	p, err := r.pathTarget(ctx, rest[0], threadHint)
	if err != nil {
		return err
	}
	var got client.IdentityAnswer
	req := &client.Request{Method: method, Path: "/v1/follows", Query: url.Values{pathParam: {p}}}
	if err := r.call(ctx, req, &got); err != nil {
		return err
	}
	follows := "nothing"
	if len(got.Identity.Follows) > 0 {
		follows = joined(got.Identity.Follows)
	}
	fmt.Fprintf(r.Stdout, "grelot: %s %s; @%s follows %s\n", done, p, safe(got.Identity.Name), follows)
	for _, line := range got.Notices {
		fmt.Fprintln(r.Stdout, "grelot: "+safe(line))
	}
	return nil
}
