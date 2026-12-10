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

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/client"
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
	if err := r.call(ctx, &client.Request{Method: http.MethodGet, Path: "/api/v1/inbox", Query: q}, &page); err != nil {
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
	err := r.peek(ctx, &client.Request{Method: http.MethodPost, Path: "/api/v1/inbox/ack", Body: &server.AckBody{Token: token}}, nil)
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
const historyPath = "/api/v1/history"

// historyLimit is the messages history prints when --limit names none.
const historyLimit = 20

func (r *run) history(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	thread := fs.String("thread", "", "")
	path := fs.String("path", "", "")
	limit := fs.Int(limitParam, historyLimit, "")
	full := fs.Bool("full", false, "")
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	switch {
	case len(rest) > 0:
		return usagef(r.verb, "unexpected %q: grelot history takes only --thread, --path, --limit, --full and --json", rest[0])
	case *thread != "" && *path != "":
		return usagef(r.verb, "name --thread or --path, not both")
	case *limit < 1:
		return usagef(r.verb, "--limit takes a count of 1 or more")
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
	head := []string{m.Ref.String(), threadLabel(&m.Thread), "from " + refName(m.Sender), stamp(m.At)}
	if m.Status != nil {
		head = append(head, "status "+string(*m.Status))
	}
	if rm := m.Removed; rm != nil {
		head = append(head, fmt.Sprintf("%s by %s at %s", rm.Kind, refName(rm.By), stamp(rm.At)))
		fmt.Fprintln(w, strings.Join(head, " · "))
		return
	}
	if m.SecretWarning != nil {
		head = append(head, "looks like it holds a secret")
	}
	if m.Thread.Kind == rule.ThreadAnnounce && m.Sender.Registered {
		head = append(head, fmt.Sprintf("reply with grelot post '@%s' …", safe(string(m.Sender.Name))))
	}
	fmt.Fprintln(w, strings.Join(head, " · ")+dataLabel)
	if m.Subject != nil && *m.Subject != "" {
		fmt.Fprintf(w, "  subject: %s\n", safe(*m.Subject))
	}
	if m.Body == nil {
		return
	}
	body := strings.TrimRight(strings.ReplaceAll(*m.Body, "\r\n", "\n"), "\n")
	lines := strings.Split(body, "\n")
	if body == "" {
		lines = nil
	}
	for i, line := range lines {
		if i == 1 && !full {
			fmt.Fprintln(w, "  (first line only: add --full for the whole body)")
			break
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
	case t.Kind == rule.ThreadTask && t.Task != nil:
		return fmt.Sprintf("%s T%d", label, *t.Task)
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

// parseRef reads post:<id> or announcement:<id>. Posts and announcements
// are numbered apart, so a bare number is refused naming both forms.
func (r *run) parseRef(s string) (wire.MessageRef, error) {
	kind, n, ok := strings.Cut(s, ":")
	id, err := strconv.ParseUint(n, 10, 64)
	k := wire.MessageKind(kind)
	if !ok || (k != wire.MessagePost && k != wire.MessageAnnouncement) || !isID(n) || err != nil || id == 0 || id > wire.MaxID {
		return wire.MessageRef{}, usagef(r.verb, "%s names no message: write post:<id> or announcement:<id>, as grelot inbox and history print them", safe(s))
	}
	return wire.MessageRef{Kind: k, ID: wire.MessageID(id)}, nil
}

// refPath is the route of the message ref names, under /api/v1.
func refPath(ref wire.MessageRef) string {
	kind := "posts"
	if ref.Kind == wire.MessageAnnouncement {
		kind = "announcements"
	}
	return "/api/v1/" + kind + "/" + strconv.FormatUint(uint64(ref.ID), 10)
}

func (r *run) receipts(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usagef(r.verb, "name one message: grelot receipts post:<id> or announcement:<id>")
	}
	ref, err := r.parseRef(rest[0])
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
	rows, err := everyPage[server.ConversationRow](ctx, r, "/api/v1/conversations", url.Values{})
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
			threadLabel(&c.Thread), c.Unread, c.Last.Ref, refName(c.Last.Sender), stamp(c.Last.At), dataLabel)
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
		return usagef(r.verb, "name one message: grelot retract post:<id> or announcement:<id>")
	}
	ref, err := r.parseRef(rest[0])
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
