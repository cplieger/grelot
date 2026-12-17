package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/server"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// announce is the target word of an announcement.
const announce = "announce"

// requireFields refuses a post missing an identity field before it is
// sent. A delegate's name is its handle and it declares no paths, so it
// declares only its description.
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
	data, err := io.ReadAll(io.LimitReader(in, wire.MaxPostBytes+1))
	if err != nil {
		return "", fmt.Errorf("grelot cannot read the body on stdin: %w", err)
	}
	if len(data) > wire.MaxPostBytes {
		return "", errors.New("grelot: the body is over 64 KiB: shorten it, or post a pushed ref instead of the content; grelot post --help")
	}
	return string(data), nil
}

func (r *run) inbox(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	limit := fs.Int(limitParam, 0, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usagef(r.verb, "unexpected %q: grelot inbox takes only --limit", rest[0])
	}
	q := url.Values{}
	r.again = r.inboxCommand()
	if *limit > 0 {
		q.Set(limitParam, strconv.Itoa(*limit))
		r.again += " --limit=" + strconv.Itoa(*limit)
	}
	r.catchPipe()
	out := r.trackOutput()
	var page server.InboxPage
	if err := r.call(ctx, &client.Request{Method: http.MethodGet, Path: "/api/inbox", Query: q}, &page); err != nil {
		return err
	}
	return r.showPage(ctx, &page, out)
}

// showPage prints an inbox page to out, the command's tracked stdout: its
// removal notices, then its messages, then acks the page with its token,
// which marks what it printed read, a page of notices alone included. A
// page it could not write whole is left unread, and any lost write fails
// it.
func (r *run) showPage(ctx context.Context, page *server.InboxPage, out *firstErr) error {
	for i := range page.Notices {
		writeNotice(out, &page.Notices[i])
	}
	if page.Token == "" {
		fmt.Fprintln(out, "grelot: no new messages")
		return out.lost()
	}
	for i := range page.Items {
		writeMessage(out, &page.Items[i], true)
	}
	if out.err != nil {
		return fmt.Errorf("the inbox page could not be written whole (%w), so nothing was marked read: run %s and read all of its output, never through head", out.err, r.again)
	}
	if err := r.ackPage(ctx, page.Token); err != nil {
		return err
	}
	return out.lost()
}

// ackPage acks a page written whole by its token and says why the ack
// did not hold; it answers an error that fails the command.
func (r *run) ackPage(ctx context.Context, token wire.PageToken) error {
	err := r.peek(ctx, &client.Request{Method: http.MethodPost, Path: "/api/inbox/ack", Body: &server.AckBody{Token: token}}, nil)
	ae, refused := errors.AsType[*client.APIError](err)
	if err == nil || refused && ae.Upgrade != "" {
		client.NoteAck(r.ConfigDir, r.Version, err != nil)
	}
	switch {
	case err != nil && ctx.Err() != nil:
		return err
	case refused && ae.HTTP >= 400 && ae.HTTP < 500:
		return r.refusedAck(ae)
	case err != nil:
		fmt.Fprintln(r.Stdout, "grelot: the ack failed; this page may show again")
	}
	return nil
}

// refusedAck is the command's error for an ack the server refused: its
// reason, the upgrade it names, then a fresh read. A retried attempt may
// follow one that committed, so it never says nothing was marked read.
func (r *run) refusedAck(ae *client.APIError) error {
	var b strings.Builder
	b.WriteString("grelot: " + ae.Msg + "\n")
	for _, line := range ae.Detail() {
		b.WriteString(line + "\n")
	}
	if ae.Upgrade != "" {
		b.WriteString("grelot: if that refusal names something you did not send, this client may be out of date: " + ae.Upgrade + "\n")
	}
	b.WriteString("grelot: the server refused this attempt. Read a fresh page to see what remains: run " + r.again)
	return errors.New(b.String())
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

// limitParam is a list row's page size query parameter.
const limitParam = "limit"

// historyPath is the history row.
const historyPath = "/api/history"

// historyLimit is the messages history prints when --limit names none.
const historyLimit = 20

func (r *run) history(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	thread := fs.String("thread", "", "")
	path := fs.String("path", "", "")
	about := fs.String("about", "", "")
	choice := fs.String("choice", "", "")
	limit := fs.Int(limitParam, historyLimit, "")
	full := fs.Bool("full", false, "")
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	switch {
	case len(rest) > 0:
		return usagef(r.verb, "unexpected %q: grelot history takes only --thread, --path, --about, --choice, --limit, --full and --json", rest[0])
	case *thread != "" && *path != "", *about != "" && (*thread != "" || *path != ""):
		return usagef(r.verb, "name one of --thread, --path or --about")
	case *limit < 1:
		return usagef(r.verb, "--limit takes a count of 1 or more")
	case *about != "":
		return r.aboutHistory(ctx, *about, *choice, *limit, *full)
	case *choice != "":
		return usagef(r.verb, "--choice goes only with a poll: --about=poll:<id> --choice=<key>")
	}
	msgs, err := r.historyRows(ctx, *thread, *path, *limit)
	if err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(msgs)
	}
	if len(msgs) == 0 {
		fmt.Fprintln(r.Stdout, "grelot: no messages match")
		return nil
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		writeMessage(r.Stdout, &msgs[i], *full)
	}
	return nil
}

// aboutHistory prints one root's header, then its newest limit comments,
// newest last; choice keeps a poll's ballots of that option.
func (r *run) aboutHistory(ctx context.Context, arg, choice string, limit int, full bool) error {
	about, err := r.aboutArg(arg)
	switch {
	case err != nil:
		return err
	case about.Kind == rule.AboutNone:
		return usagef(r.verb, "--about names a root: task:T<n>, post:<id> or poll:<id>; leave it out to list the roots")
	case choice != "" && about.Kind != rule.AboutPoll:
		return usagef(r.verb, "--choice goes only with a poll: --about=poll:<id> --choice=<key>")
	}
	page, err := r.aboutPage(ctx, &about, choice, limit)
	if err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(page)
	}
	if !r.writeRoot(page.Root, full) {
		fmt.Fprintf(r.Stdout, "grelot: %s is gone; its comments that remain follow\n", rootName(about.Kind, about.ID))
	}
	if len(page.Items) == 0 {
		fmt.Fprintln(r.Stdout, "grelot: no comments")
	}
	for i := len(page.Items) - 1; i >= 0; i-- {
		writeRow(r.Stdout, &page.Items[i], full, true)
	}
	return nil
}

// aboutPage reads the newest limit comments on about's root, and the
// root, in one history read.
func (r *run) aboutPage(ctx context.Context, about *server.PostAbout, choice string, limit int) (*server.HistoryPage, error) {
	q := url.Values{limitParam: {strconv.Itoa(limit)}, "about": {string(about.Kind) + ":" + strconv.FormatInt(int64(*about.ID), 10)}}
	if choice != "" {
		q.Set("choice", choice)
	}
	var page server.HistoryPage
	if err := r.call(ctx, &client.Request{Method: http.MethodGet, Path: historyPath, Query: q}, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

// writeRoot prints an about read's root: a task's record line and its
// opening post, a poll's header, or a post; false when the root is gone.
func (r *run) writeRoot(root *server.HistoryRoot, full bool) bool {
	switch {
	case root == nil:
		return false
	case root.Task != nil:
		r.writeTask(r.Stdout, &root.Task.TaskRow)
		if root.Opened != nil {
			writeMessage(r.Stdout, root.Opened, full)
		}
	case root.Message != nil && root.Message.Poll != nil && root.Message.Removed == nil:
		writePollHeader(r.Stdout, root.Message, full)
	case root.Message != nil:
		writeMessage(r.Stdout, root.Message, full)
	default:
		return false
	}
	return true
}

// writePollHeader prints a poll as its list's header: poll <id>, its
// question, its state and counts, then its row's line, the reader's
// ballot and the context.
func writePollHeader(w io.Writer, m *server.MessageRow, full bool) {
	question := ""
	if m.Subject != nil {
		question = " " + strconv.Quote(safe(*m.Subject))
	}
	rest := strings.TrimPrefix(messageHead(m, false), m.Ref.String()+" · ")
	fmt.Fprintf(w, "poll %d%s · %s · %s\n", m.Ref.ID, question, pollSummary(m.Poll), rest)
	writeMine(w, m.Poll)
	if m.Body != nil {
		writeBody(w, *m.Body, full)
	}
}

// historyRows reads the newest limit messages of the thread or the path
// named, or of every thread when neither is.
func (r *run) historyRows(ctx context.Context, thread, path string, limit int) ([]server.MessageRow, error) {
	if path != "" {
		p, err := r.pathTarget(ctx, path, threadHint)
		if err != nil {
			return nil, err
		}
		return r.pathHistory(ctx, p, limit)
	}
	q := url.Values{limitParam: {strconv.Itoa(limit)}}
	if thread != "" {
		if !isID(thread) {
			return nil, usagef(r.verb, "--thread %s is not a thread id: grelot threads lists them", safe(thread))
		}
		q.Set("thread", thread)
	}
	var got httpwire.List[server.MessageRow]
	if err := r.call(ctx, &client.Request{Method: http.MethodGet, Path: historyPath, Query: q}, &got); err != nil {
		return nil, err
	}
	return got.Items, nil
}

// pathHistory is the newest limit messages of the path threads at or
// under p, read from every thread's history, since history.list selects
// by thread alone.
func (r *run) pathHistory(ctx context.Context, p string, limit int) ([]server.MessageRow, error) {
	var out []server.MessageRow
	q := url.Values{}
	for range maxListPages {
		var page httpwire.List[server.MessageRow]
		if err := r.call(ctx, &client.Request{Method: http.MethodGet, Path: historyPath, Query: q}, &page); err != nil {
			return nil, err
		}
		if out = append(out, under(page.Items, p)...); len(out) >= limit {
			return out[:limit], nil
		}
		if page.NextCursor == "" {
			return out, nil
		}
		next, err := withCursor(q, page.NextCursor)
		if err != nil {
			return nil, err
		}
		q = next
	}
	return out, nil
}

// under keeps the messages of the threads at, under or above p.
func under(ms []server.MessageRow, p string) []server.MessageRow {
	var out []server.MessageRow
	for i := range ms {
		if th := &ms[i].Thread; th.Path != nil && overlaps(string(*th.Path), p) {
			out = append(out, ms[i])
		}
	}
	return out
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

// writeMessage prints one message, with the data label on its header line
// and the body quoted with "|"; full false prints the body's first line
// only. An announcement's header names the command that replies to its
// sender. A removed message prints as its tombstone.
func writeMessage(w io.Writer, m *server.MessageRow, full bool) {
	writeRow(w, m, full, false)
}

// writeRow prints m as writeMessage does; inList prints a comment under
// its root's header, so its line names neither the root nor the thread.
func writeRow(w io.Writer, m *server.MessageRow, full, inList bool) {
	fmt.Fprintln(w, messageHead(m, inList))
	if m.Removed != nil {
		return
	}
	for i := range m.Opens {
		fmt.Fprintln(w, "  "+openedLine(&m.Opens[i], m))
	}
	if m.About.Kind == rule.AboutNone && m.Subject != nil && *m.Subject != "" {
		fmt.Fprintf(w, "  subject: %s\n", safe(*m.Subject))
	}
	if p := m.Poll; p != nil {
		fmt.Fprintln(w, "  poll: "+pollSummary(p))
		writeMine(w, p)
	}
	if m.Body != nil {
		writeBody(w, *m.Body, full)
	}
}

// messageHead is a message's header line: its reference, marked when the
// reader's copy was replaced; a comment's root and its sender's line; a
// server post's words; the thread, unless inList; the time; and the data
// label, absent on a tombstone. A root that takes comments ends with its
// count and, when the reader does not follow it, the follow command.
func messageHead(m *server.MessageRow, inList bool) string {
	head := append(headWho(m, inList), stamp(m.At))
	if rm := m.Removed; rm != nil {
		head = append(head, fmt.Sprintf("%s by %s at %s", rm.Kind, refName(rm.By), stamp(rm.At)))
		return strings.Join(head, " · ")
	}
	if m.SecretWarning != nil {
		head = append(head, "looks like it holds a secret")
	}
	if m.Thread.Kind == rule.ThreadAnnounce && m.Sender != nil && m.Sender.Registered && m.Poll == nil && m.About.Kind == rule.AboutNone {
		head = append(head, fmt.Sprintf("reply with grelot post '@%s' --about=none …", safe(string(m.Sender.Name))))
	}
	if takesComments(m) {
		kind := rule.AboutPost
		if m.Poll != nil {
			kind = rule.AboutPoll
		}
		id := wire.RootID(m.Ref.ID)
		head = append(head, commentsLine(kind, &id, *m.Comments, m.Following != nil && *m.Following))
	}
	return strings.Join(head, " · ") + dataLabel
}

// headWho is a header line's reference, root, sender or words, and
// thread: a root names its thread before its sender, a comment after.
func headWho(m *server.MessageRow, inList bool) []string {
	ref := m.Ref.String()
	if m.ReplacedAt != nil {
		ref += " (replaced " + stamp(*m.ReplacedAt) + ")"
	}
	head := []string{ref}
	comment := m.About.Kind != rule.AboutNone
	if comment && !inList {
		head = append(head, reLabel(&m.About))
	}
	who := "from " + senderName(m.Sender)
	switch {
	case m.Status != nil:
		who = statusWords(m)
	case comment && m.Removed == nil:
		who = said(m)
	}
	switch {
	case inList:
		head = append(head, who)
	case comment || m.Status != nil:
		head = append(head, who, threadLabel(&m.Thread))
	default:
		head = append(head, threadLabel(&m.Thread), who)
	}
	return slices.DeleteFunc(head, func(s string) bool { return s == "" })
}

// takesComments is whether m is a root other posts may comment on: an
// agent's post in a path thread, or a poll wherever it is.
func takesComments(m *server.MessageRow) bool {
	return m.Comments != nil && m.Status == nil && m.About.Kind == rule.AboutNone &&
		(m.Poll != nil || m.Thread.Kind == rule.ThreadPath)
}

// said is a comment's sender and subject, a ballot's choice between them.
func said(m *server.MessageRow) string {
	line := senderName(m.Sender)
	if m.Choice != nil {
		line += " " + safe(string(*m.Choice))
	}
	if m.Subject != nil {
		line += ": " + safe(*m.Subject)
	}
	return line
}

// statusWords words a server post from its status and fact; an opening
// post's words are its task lines.
func statusWords(m *server.MessageRow) string {
	by := ""
	if m.Actor != nil {
		by = " by " + refName(*m.Actor)
	}
	switch *m.Status {
	case rule.StatusOpened, rule.StatusPromoted:
		return ""
	case rule.StatusGiven:
		if m.To != nil {
			return "given to " + refName(*m.To) + by
		}
	case rule.StatusUnowned:
		if m.Reason != nil {
			return "unowned, " + freedPhrase[*m.Reason]
		}
	case rule.StatusDraftDue:
		return "its revisit date is due"
	case rule.StatusPollReached:
		if m.Count != nil {
			return fmt.Sprintf("reached %d ballots · %s", *m.Count, tally(m.Counts))
		}
	case rule.StatusPollClosed:
		return "closed · " + outcome(m.Result) + " · " + tally(m.Counts)
	default:
		// Any other status is worded by its name and actor, below.
	}
	return string(*m.Status) + by
}

// openedLine is one task an opening post opens, with its comment count
// and, when the reader does not follow it, the follow command.
func openedLine(o *server.OpenedRow, m *server.MessageRow) string {
	line := fmt.Sprintf("T%d %s %s", o.ID, strconv.Quote(safe(o.Title)), *m.Status)
	if m.Thread.Path != nil {
		line += " in " + safe(string(*m.Thread.Path))
	}
	if m.Actor != nil {
		line += " by " + refName(*m.Actor)
	}
	if o.Ready {
		line += ", ready"
	} else {
		line += ", not ready"
	}
	id := wire.RootID(o.ID)
	return line + " · " + commentsLine(rule.AboutTask, &id, o.Comments, o.Following)
}

// pollSummary is a poll's state and close, each option's count and the
// ballot count that wakes its author, or once closed its result.
func pollSummary(p *server.PollRow) string {
	parts := []string{"open until " + stamp(p.ClosesAt)}
	if p.State == server.PollClosed {
		parts = []string{"closed " + stamp(p.ClosesAt), outcome(p.Result)}
	}
	parts = append(parts, tally(p.Options))
	if p.BallotCount != nil && p.State == server.PollOpen {
		parts = append(parts, fmt.Sprintf("ballot count %d", *p.BallotCount))
	}
	if p.Task != nil {
		parts = append(parts, fmt.Sprintf("about T%d", p.Task.ID))
	}
	return strings.Join(parts, " · ")
}

// writeMine prints the reader's live ballot in a poll and, while its
// window lasts, the command that replaces it.
func writeMine(w io.Writer, p *server.PollRow) {
	b := p.Mine
	if b == nil {
		return
	}
	line := fmt.Sprintf("  your ballot: %s %s", b.Ref, safe(string(b.Choice)))
	if b.ReplaceBy != nil {
		line += fmt.Sprintf(" · change it with grelot replace %s <subject> --choice=<key> before %s", b.Ref, stamp(*b.ReplaceBy))
	}
	fmt.Fprintln(w, line)
}

// tally is each option's count in declared order: A 3 · B 1 · C 0.
func tally(counts []server.OptionCountRow) string {
	parts := make([]string, len(counts))
	for i, c := range counts {
		parts[i] = fmt.Sprintf("%s %d", safe(string(c.Option)), c.Count)
	}
	return strings.Join(parts, " · ")
}

// outcome words a closed poll's result: won A, tied A, B or no ballots.
func outcome(r *server.PollResultRow) string {
	if r == nil {
		return "no result"
	}
	keys := make([]string, len(r.Options))
	for i, k := range r.Options {
		keys[i] = safe(string(k))
	}
	switch r.Outcome {
	case rule.OutcomeWon:
		return "won " + strings.Join(keys, ", ")
	case rule.OutcomeTied:
		return "tied " + strings.Join(keys, ", ")
	}
	return "no ballots"
}

// writeBody prints body quoted with "|", its first line only unless full.
func writeBody(w io.Writer, body string, full bool) {
	body = strings.TrimRight(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	if body == "" {
		return
	}
	for i, line := range strings.Split(body, "\n") {
		if i == 1 && !full {
			fmt.Fprintln(w, "  (first line only: add --full for the whole body)")
			return
		}
		if line = safe(line); strings.TrimSpace(line) == "" {
			fmt.Fprintln(w, "  |")
			continue
		}
		fmt.Fprintf(w, "  | %s\n", line)
	}
}

// threadLabel names a message's thread: its id and what it is about.
func threadLabel(t *server.Thread) string {
	label := fmt.Sprintf("thread %d", t.ID)
	switch {
	case t.Kind == rule.ThreadPath && t.Path != nil:
		return label + " " + safe(string(*t.Path))
	case t.Kind == rule.ThreadDirect && t.Direct != nil:
		return label + " direct with " + refName(*t.Direct)
	}
	return label + " " + string(t.Kind)
}

// writeNotice prints a removal notice: a message or a thread the reader
// had read is gone, which never says what it held.
func writeNotice(w io.Writer, n *server.NoticeRow) {
	what := fmt.Sprintf("thread %d", n.Thread)
	if n.Ref != nil {
		what = fmt.Sprintf("%s in thread %d", n.Ref, n.Thread)
	}
	fmt.Fprintf(w, "grelot: %s, which you read, was %s by %s at %s\n", what, n.Kind, refName(n.By), stamp(n.At))
}

// refForms names every message reference, for a refusal of a bare
// number or an unknown kind.
const refForms = "post:<id>, poll:<id> or announcement:<id>"

// parseRef reads post:<id>, poll:<id> or announcement:<id>. Posts and
// announcements are numbered apart, so a bare number is refused naming
// forms.
func (r *run) parseRef(s, forms string) (ids.MessageRef, error) {
	kind, n, ok := strings.Cut(s, ":")
	id, err := strconv.ParseUint(n, 10, 64)
	k := ids.MessageKind(kind)
	if !ok || !slices.Contains(k.Values(), kind) || !isID(n) || err != nil || id == 0 || id > wire.MaxID {
		return ids.MessageRef{}, usagef(r.verb, "%s names no message: write %s, as grelot inbox and history print them", safe(s), forms)
	}
	return ids.MessageRef{Kind: k, ID: ids.Message(id)}, nil
}

// refPath is the route of the message ref names, under /api; a poll is
// a post there.
func refPath(ref ids.MessageRef) string {
	kind := "posts"
	if ref.Kind == ids.MessageAnnouncement {
		kind = "announcements"
	}
	return "/api/" + kind + "/" + strconv.FormatInt(int64(ref.ID), 10)
}

func (r *run) receipts(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usagef(r.verb, "name one message: grelot receipts post:<id>, poll:<id> or announcement:<id>")
	}
	ref, err := r.parseRef(rest[0], refForms)
	if err != nil {
		return err
	}
	var got server.ReceiptsAnswer
	if err := r.call(ctx, &client.Request{Method: http.MethodGet, Path: refPath(ref) + "/receipts"}, &got); err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(&got)
	}
	read := 0
	for i := range got.Receipts {
		v := &got.Receipts[i]
		state := "unread"
		if v.Read != nil {
			state = "read at " + stamp(*v.Read)
			read++
		}
		if v.Woken {
			state += " · woken"
		}
		fmt.Fprintf(r.Stdout, "  %s · %s\n", refName(v.Who), state)
	}
	fmt.Fprintf(r.Stdout, "grelot: %d of %d have read %s\n", read, len(got.Receipts), ref)
	return nil
}

func (r *run) threads(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usagef(r.verb, "unexpected %q: grelot threads takes only --json", rest[0])
	}
	rows, err := everyPage[server.ConversationRow](ctx, r, "/api/conversations", url.Values{})
	if err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(rows)
	}
	if len(rows) == 0 {
		fmt.Fprintln(r.Stdout, "grelot: no thread")
		return nil
	}
	for i := range rows {
		c := &rows[i]
		fmt.Fprintf(r.Stdout, "%s · %d unread · last %s from %s at %s%s\n",
			threadLabel(&c.Thread), c.Unread, c.Last.Ref, senderName(c.Last.Sender), stamp(c.Last.At), dataLabel)
	}
	return nil
}

// lineRemovalLeaks is said with every removal: it stops new readers, never
// the ones who read the text.
const lineRemovalLeaks = "grelot: removal stops new readers, never those who already read it, and the text leaves the server's live file at its next restart: rotate a leaked secret first"

func (r *run) retract(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usagef(r.verb, "name one message: grelot retract post:<id>, poll:<id> or announcement:<id>")
	}
	ref, err := r.parseRef(rest[0], refForms)
	if err != nil {
		return err
	}
	var got server.MessageRow
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: refPath(ref) + "/retract"}, &got); err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(&got)
	}
	writeMessage(r.Stdout, &got, false)
	fmt.Fprintln(r.Stdout, lineRemovalLeaks)
	return nil
}
