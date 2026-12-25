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
)

// maxBody is the largest text the server takes.
const maxBody = 64 << 10

// announce is the target word of an announcement.
const announce = "announce"

const messagesPath = "/api/messages"

// letter is a message to send.
type letter struct {
	Self      *change  `json:"self,omitempty"`
	Vote      *newVote `json:"vote,omitempty"`
	Path      string   `json:"path,omitempty"`
	Subject   string   `json:"subject"`
	Text      string   `json:"text"`
	To        []string `json:"to,omitempty"`
	Replaces  int      `json:"replaces,omitempty"`
	Everybody bool     `json:"everybody,omitempty"`
}

type newVote struct {
	Options []string `json:"options"`
	Wanted  int      `json:"wanted,omitempty"`
	Minutes int      `json:"minutes"`
}

// selfFlags are the three every post fills in: others choose whom to write
// to by them.
type selfFlags struct {
	name, about *string
	paths       list
}

func (r *run) post(ctx context.Context, args []string) error { return r.newMessage(ctx, args, false) }

func (r *run) vote(ctx context.Context, args []string) error { return r.newMessage(ctx, args, true) }

func (r *run) newMessage(ctx context.Context, args []string, vote bool) error {
	fs := flags(r.verb)
	var self selfFlags
	self.name, self.about = fs.String("name", "", ""), fs.String("desc", "", "")
	fs.Var(&self.paths, "paths", "")
	replaces := fs.Int("replaces", 0, "")
	var options stringsFlag
	var wanted *int
	open := new(time.Duration)
	if vote {
		fs.Var(&options, "option", "")
		wanted, open = fs.Int("wanted", 0, ""), fs.Duration("for", 24*time.Hour, "")
	}
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	switch {
	case vote && (len(rest) != 2 || len(options) < 2):
		return usagef(r.verb, "ask on a path, with the text on stdin: grelot vote <path> <subject> --option <answer> --option <answer> [--wanted=<n>] [--for=24h] --name ... --paths ... --desc ...")
	case len(rest) != 2:
		return usagef(r.verb, "name the place and the subject, with the text on stdin: grelot post <path | '@name,@name' | announce> <subject> --name <name> --paths <path>,... --desc <text>")
	}
	m := letter{Subject: rest[1], Replaces: *replaces}
	if vote {
		m.Vote = &newVote{Options: options, Wanted: *wanted, Minutes: int(open.Minutes())}
	}
	if m.Self, err = r.self(ctx, &self); err != nil {
		return err
	}
	switch to := rest[0]; {
	case to == announce:
		m.Everybody = true
	case strings.HasPrefix(to, "@"):
		var names list
		_ = names.Set(to)
		for _, n := range names {
			m.To = append(m.To, strings.TrimPrefix(n, "@"))
		}
	default:
		if _, isID := messageID(to); isID {
			return usagef(r.verb, "%s is a message: answer it with grelot reply %s", to, to)
		}
		if m.Path, err = r.place(ctx, to); err != nil {
			return err
		}
	}
	if m.Text, err = readBody(r.Stdin); err != nil {
		return err
	}
	return r.send(ctx, messagesPath, &m, m.Text)
}

// stringsFlag is a flag that may repeat and keeps each value whole.
type stringsFlag []string

func (s *stringsFlag) String() string     { return strings.Join(*s, " / ") }
func (s *stringsFlag) Set(v string) error { *s = append(*s, v); return nil }

// self refuses a post that leaves out one of the three, and answers what
// they change.
func (r *run) self(ctx context.Context, f *selfFlags) (*change, error) {
	var missing []string
	if *f.name == "" {
		missing = append(missing, "--name")
	}
	if len(f.paths) == 0 {
		missing = append(missing, "--paths")
	}
	if *f.about == "" {
		missing = append(missing, "--desc")
	}
	if len(missing) > 0 {
		return nil, usagef(r.verb, "every new message says who you are; %s is missing: give a new value, or %q to keep it", strings.Join(missing, ", "), noChange)
	}
	return r.change(ctx, *f.name, *f.about, f.paths)
}

var errNoText = errors.New("no text came on stdin: pipe it in, as in echo \"your text\" | grelot reply 17")

func readBody(in io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(in, maxBody+1))
	if err != nil {
		return "", fmt.Errorf("grelot cannot read the text on stdin: %w", err)
	}
	if len(data) > maxBody {
		return "", errors.New("the text is over 64 KiB: shorten it, or push the content and name the ref")
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", errNoText
	}
	return string(data), nil
}

func (r *run) reply(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	choice := fs.String("choice", "", "")
	replaces := fs.Int("replaces", 0, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	id, ok := 0, false
	if len(rest) == 1 {
		if task, isTask := taskID(rest[0]); isTask && *choice == "" && *replaces == 0 {
			return r.replyTask(ctx, task)
		}
		id, ok = messageID(rest[0])
	}
	if !ok {
		return usagef(r.verb, "name the message or the task you answer, with the text on stdin: grelot reply <number|T31> [--choice <a vote's answer>]")
	}
	body := map[string]any{}
	if *choice != "" {
		body["choice"] = *choice
	}
	if *replaces != 0 {
		body["replaces"] = *replaces
	}
	text := ""
	if *choice == "" || r.StdinPiped {
		if text, err = readBody(r.Stdin); err != nil && (*choice == "" || !errors.Is(err, errNoText)) {
			return err
		}
	}
	if text != "" {
		body["text"] = text
	}
	return r.send(ctx, fmt.Sprintf("%s/%d/replies", messagesPath, id), body, text)
}

// replyTask writes about a task.
func (r *run) replyTask(ctx context.Context, id int) error {
	text, err := readBody(r.Stdin)
	if err != nil {
		return err
	}
	return r.send(ctx, fmt.Sprintf("%s/%d/replies", tasksPath, id), map[string]string{"text": text}, text)
}

// send posts a message and says what became of it.
func (r *run) send(ctx context.Context, path string, body any, text string) error {
	res, err := r.paths()
	if err != nil {
		return err
	}
	finding, local := res.ScanLocal(ctx, text)
	var got client.Delivery
	if err := r.call(ctx, http.MethodPost, path, body, &got); err != nil {
		if ue, ok := errors.AsType[*client.UnreachableError](err); ok && ue.Timeout {
			return errors.New("the server did not answer in time, so nobody knows whether the message went out: look with grelot history before you send it again")
		}
		return err
	}
	if m, ok := body.(*letter); ok && m.Self != nil && m.Self.About != "" {
		r.descSent()
	}
	r.sent(&got, finding, local)
	return nil
}

func (r *run) sent(got *client.Delivery, finding canon.Finding, local bool) {
	woken := make([]string, 0, len(got.Woken))
	elsewhere := false
	for _, w := range got.Woken {
		woken = append(woken, "@"+safe(w.Name))
		elsewhere = elsewhere || !w.SameMachine
	}
	whom := "nobody"
	if len(woken) > 0 {
		whom = strings.Join(woken, ", ")
	}
	fmt.Fprintf(r.Stdout, "grelot: message %d is out; it wakes %s", got.ID, whom)
	if got.Quiet > 0 {
		fmt.Fprintf(r.Stdout, ", and %d more read it at their next turn", got.Quiet)
	}
	fmt.Fprintln(r.Stdout)
	r.sayDeaf(got.Woken)
	if local && elsewhere {
		fix := "send its content, or push it and name the ref"
		if finding.Canonical != "" {
			fix = "write " + finding.Canonical
		}
		fmt.Fprintf(r.Stdout, "grelot: not everybody is on this machine and can read %s: %s\n", safe(finding.Token), fix)
	}
	for _, line := range got.Notes {
		fmt.Fprintln(r.Stdout, "grelot: "+safe(line))
	}
}

// sayDeaf names those a message was to wake and nothing wakes now.
func (r *run) sayDeaf(woken []client.Reached) {
	var deaf []string
	for _, w := range woken {
		if w.Listens {
			continue
		}
		d := "@" + safe(w.Name)
		if w.Seen != nil {
			d += " (last seen " + ago(r.now().Sub(*w.Seen)) + " ago)"
		}
		deaf = append(deaf, d)
	}
	if len(deaf) > 0 {
		fmt.Fprintf(r.Stdout, "grelot: no watcher runs for %s: it is read when that session next runs, so do not wait for it\n", strings.Join(deaf, ", "))
	}
}

func (r *run) inbox(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	limit := fs.Int("limit", 20, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usagef(r.verb, "unexpected %q: grelot inbox takes only --limit", rest[0])
	}
	return r.showBox(ctx, *limit)
}

// screen is about how many bytes of text one answer prints: a tool shows its
// agent no more than some 30,000 characters of a command's output, and what
// it cuts off would be marked as read.
const screen = "20000"

// bytesParam is the query parameter that carries screen.
const bytesParam = "bytes"

// showBox prints what is new, then marks what it printed as read. A page it
// could not write whole stays unread.
func (r *run) showBox(ctx context.Context, limit int) error {
	r.catchPipe()
	out := r.trackOutput()
	var page client.Messages
	if err := r.ask(ctx, &client.Request{Method: http.MethodGet, Path: "/api/box", Query: url.Values{"limit": {strconv.Itoa(limit)}, bytesParam: {screen}}}, &page); err != nil {
		return err
	}
	if len(page.Messages) == 0 {
		fmt.Fprintln(out, "grelot: nothing new")
		return out.err
	}
	for i := range page.Messages {
		writeMessage(out, &page.Messages[i], "")
	}
	if out.err != nil {
		return fmt.Errorf("the messages could not be written whole (%w), so none is marked read: run grelot inbox again and read all of its output, never through head", out.err)
	}
	a, err := r.client()
	if err != nil {
		return err
	}
	var left struct {
		You client.You `json:"you"`
	}
	upTo := page.Messages[len(page.Messages)-1].ID
	if _, err := a.Do(ctx, &client.Request{Method: http.MethodPost, Path: "/api/box/read", Body: map[string]int{"up_to": upTo}}, &left); err != nil {
		if ctx.Err() != nil {
			return err
		}
		fmt.Fprintln(out, "grelot: marking them as read failed, so they may show again: "+safe(err.Error()))
		return out.err
	}
	if left.You.Unread > 0 {
		fmt.Fprintf(out, "grelot: %d more: run grelot inbox again\n", left.You.Unread)
	}
	return out.err
}

// The kinds of message that are printed in their own way.
const (
	kindNote  = "note"
	kindReply = "reply"
)

// writeMessage prints one message: a line that says what it is and that its
// text is data, the text quoted, and how to answer.
func writeMessage(w io.Writer, m *client.Message, indent string) {
	head := append([]string{"message " + strconv.Itoa(m.ID)}, route(m)...)
	if m.Task != 0 {
		head = append(head, "about "+tid(m.Task))
	}
	head = append(head, stamp(m.At))
	label := dataLabel
	if m.Kind == kindNote && m.Text == "" {
		label = ""
	}
	fmt.Fprintf(w, "%s%s%s\n", indent, strings.Join(head, " · "), label)
	writeContent(w, m, indent)
	writeVote(w, m, indent)
	if m.Kind != kindNote && indent == "" {
		writeAnswerHint(w, m)
	}
}

// route says for the first line where a message stands and who sent it.
func route(m *client.Message) []string {
	switch m.Kind {
	case kindNote:
		return []string{"from grelot"}
	case kindReply:
		return []string{fmt.Sprintf("answers %d", m.Answers), "from " + sender(m)}
	case "direct":
		to := "you"
		if len(m.To) > 1 || m.Why == "" {
			to = "@" + strings.Join(m.To, ", @")
		}
		return []string{"to " + safe(to), "from " + sender(m)}
	case "announcement":
		return []string{"to everybody", "from " + sender(m)}
	}
	return []string{m.Kind + " on " + safe(m.Path), "from " + sender(m)}
}

// writeContent prints what a message says, under its first line.
func writeContent(w io.Writer, m *client.Message, indent string) {
	if (m.Kind != kindReply || indent == "") && m.Subject != "" {
		fmt.Fprintf(w, "%s  subject: %s\n", indent, safe(m.Subject))
	}
	if m.Choice != "" {
		fmt.Fprintf(w, "%s  chooses: %s\n", indent, safe(m.Choice))
	}
	if m.Newer != 0 {
		fmt.Fprintf(w, "%s  its text is replaced by message %d\n", indent, m.Newer)
	}
	writeText(w, m.Text, indent)
}

// writeText prints another agent's text, each line quoted.
func writeText(w io.Writer, s, indent string) {
	if text := strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n"); text != "" {
		for l := range strings.SplitSeq(text, "\n") {
			fmt.Fprintln(w, strings.TrimRight(indent+"  | "+safe(l), " "))
		}
	}
}

// writeAnswerHint says how to answer a message and how to read its replies.
func writeAnswerHint(w io.Writer, m *client.Message) {
	answer := fmt.Sprintf("grelot reply %d", m.ID)
	if m.Task != 0 && m.Kind != kindReply {
		answer = "grelot reply " + tid(m.Task) + ", take it: grelot task take " + tid(m.Task)
	}
	if m.Vote != nil && !m.Vote.Closed {
		answer += " --choice '<answer>'"
	}
	if m.Replies > 0 {
		replies := "1 reply"
		if m.Replies > 1 {
			replies = strconv.Itoa(m.Replies) + " replies"
		}
		answer += fmt.Sprintf(" · %s: grelot show %d", replies, m.ID)
	}
	fmt.Fprintln(w, "  answer: "+answer)
}

func sender(m *client.Message) string {
	if m.From == "" {
		return "an agent that is gone"
	}
	return "@" + safe(m.From) + " (" + safe(m.Host) + ")"
}

func writeVote(w io.Writer, m *client.Message, indent string) {
	if m.Vote == nil {
		return
	}
	state := "open until " + stamp(m.Vote.Until)
	if m.Vote.Closed {
		state = "ended"
	}
	fmt.Fprintf(w, "%s  vote, %s:\n", indent, state)
	for _, o := range m.Vote.Options {
		by := ""
		if len(o.By) > 0 {
			by = " (@" + safe(strings.Join(o.By, ", @")) + ")"
		}
		fmt.Fprintf(w, "%s    %d  %s%s\n", indent, len(o.By), safe(o.Text), by)
	}
}

func (r *run) show(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	after := fs.Int("after", 0, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	id, err := r.oneID(rest, "read it with its replies")
	if err != nil {
		return err
	}
	q := url.Values{bytesParam: {screen}}
	if *after > 0 {
		q.Set("after", strconv.Itoa(*after))
	}
	var c client.Conversation
	if err := r.ask(ctx, &client.Request{Method: http.MethodGet, Path: fmt.Sprintf("%s/%d", messagesPath, id), Query: q}, &c); err != nil {
		return err
	}
	writeMessage(r.Stdout, &c.Message, "")
	for i := range c.Replies {
		writeMessage(r.Stdout, &c.Replies[i], "  ")
	}
	if c.More && len(c.Replies) > 0 {
		fmt.Fprintf(r.Stdout, "grelot: later replies: grelot show %d --after=%d\n", id, c.Replies[len(c.Replies)-1].ID)
	}
	return nil
}

func (r *run) oneID(args []string, why string) (int, error) {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return 0, err
	}
	if len(rest) == 1 {
		if id, ok := messageID(rest[0]); ok {
			return id, nil
		}
	}
	return 0, usagef(r.verb, "name one message to %s: grelot %s <number>", why, r.verb)
}

func (r *run) retract(ctx context.Context, args []string) error {
	id, err := r.oneID(args, "take it back")
	if err != nil {
		return err
	}
	if err := r.call(ctx, http.MethodDelete, fmt.Sprintf("%s/%d", messagesPath, id), nil, nil); err != nil {
		return err
	}
	fmt.Fprintf(r.Stdout, "grelot: message %d is taken back; who had not read it never learns of it\n", id)
	return nil
}

func (r *run) history(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	path := fs.String("path", "", "")
	from := fs.String("from", "", "")
	text := fs.String("grep", "", "")
	before := fs.Int("before", 0, "")
	limit := fs.Int("limit", 20, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usagef(r.verb, "unexpected %q: grelot history takes only flags", rest[0])
	}
	q := url.Values{"limit": {strconv.Itoa(*limit)}, bytesParam: {screen}}
	if *path != "" {
		p, err := r.place(ctx, *path)
		if err != nil {
			return err
		}
		q.Set(pathParam, p)
	}
	if *from != "" {
		q.Set("from", strings.TrimPrefix(*from, "@"))
	}
	if *text != "" {
		q.Set("text", *text)
	}
	if *before > 0 {
		q.Set("before", strconv.Itoa(*before))
	}
	var got client.Messages
	if err := r.ask(ctx, &client.Request{Method: http.MethodGet, Path: messagesPath, Query: q}, &got); err != nil {
		return err
	}
	if len(got.Messages) == 0 {
		fmt.Fprintln(r.Stdout, "grelot: no message matches")
		return nil
	}
	for i := range got.Messages {
		writeMessage(r.Stdout, &got.Messages[i], "")
	}
	if got.More {
		fmt.Fprintf(r.Stdout, "grelot: older ones: add --before=%d\n", got.Messages[len(got.Messages)-1].ID)
	}
	return nil
}
