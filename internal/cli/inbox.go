package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/grelot/internal/wire"
)

const (
	// hold is the longest that the server keeps a call open, and holdMargin how much longer
	// its answer may take.
	hold       = 55 * time.Second
	holdMargin = 15 * time.Second
	// pageBytes is how much of the inbox is asked for at first, and pageLeast the least that
	// can be asked for.
	pageBytes = 24_000
	pageLeast = 1_000
)

// inbox is grelot inbox: it prints what is new, what woke first, and then confirms what it
// has printed. What was not confirmed comes again.
func (r *run) inbox(ctx context.Context, args []string) error {
	fs := r.flags()
	var wait span
	fs.Var(&wait, "wait", "")
	again := fs.Bool("again", false, "")
	if _, err := r.parse(fs, args, 0); err != nil {
		return err
	}
	if _, err := r.calls(); err != nil {
		return err
	}
	in, body, err := r.waited(ctx, r.Now().Add(time.Duration(wait)), *again)
	if err != nil {
		return err
	}
	if r.asJSON {
		r.out.json(body)
	} else if err := r.showInbox(ctx, in, *again); err != nil {
		return err
	}
	if in.Page == "" {
		return nil
	}
	if err := r.out.lost(); err != nil {
		return fmt.Errorf("%w. Nothing counts as read: run `grelot inbox` again, and let it print to its end", err)
	}
	read := post("/api/inbox/read", wire.Read{Page: wire.Mark(in.Page)})
	read.Repeats = true
	if _, err := r.ask(ctx, read, nil); err != nil {
		return fmt.Errorf("the server does not know that you have read this, so it comes again (%w)", err)
	}
	return nil
}

// waited asks for the inbox until something is new that wakes, or the time is over.
func (r *run) waited(ctx context.Context, until time.Time, again bool) (*wire.Inbox, []byte, error) {
	for {
		c := get("/api/inbox")
		if again {
			c.Query.Set("again", "true")
		}
		left := min(until.Sub(r.Now()), hold)
		if left >= time.Millisecond {
			c.Query.Set("wait_ms", strconv.FormatInt(left.Milliseconds(), 10))
			c.Timeout = left + holdMargin
		}
		var in wire.Inbox
		body, err := r.ask(ctx, c, &in)
		if err != nil {
			return nil, nil, err
		}
		if len(in.News) > 0 && in.News[0].Woke || !r.Now().Before(until) {
			return &in, body, nil
		}
	}
}

// showInbox prints a page. One that is longer than the tool can take is asked for again,
// smaller: what a page holds is read together, or not at all.
func (r *run) showInbox(ctx context.Context, in *wire.Inbox, again bool) error {
	for bytes := pageBytes / 2; !again && len(in.News) > 1 && r.length(in) > r.room() && bytes >= pageLeast; bytes /= 2 {
		c := get("/api/inbox", "bytes", strconv.Itoa(bytes))
		*in = wire.Inbox{}
		if _, err := r.ask(ctx, c, in); err != nil {
			return err
		}
	}
	r.status(in.Status)
	if len(in.News) == 0 {
		r.out.say("%s", map[bool]string{true: "There is no last page.", false: "Nothing is new."}[again])
		return nil
	}
	items := make([]wire.Item, len(in.News))
	for i := range in.News {
		items[i] = in.News[i].Item
	}
	r.ofOthers(myself(in.Status), items)
	for i := range in.News {
		n := &in.News[i]
		room := r.room()
		if again && len(in.News) > 1 { // a page of before, for a tool that takes less
			room = max(room/len(in.News), 500)
		}
		r.whole(&n.Item, reason(n), 0, room)
	}
	if in.Left.New > 0 {
		r.out.say("There is more, %s: `%s inbox`", fresh(&wire.Status{New: in.Left.New, Waking: in.Left.Waking}), r.self())
	}
	return nil
}

// length is how many characters a page has when it is printed.
func (r *run) length(in *wire.Inbox) int {
	var b strings.Builder
	shadow := &run{Env: r.Env, out: &printer{w: &b}}
	for i := range in.News {
		shadow.whole(&in.News[i].Item, reason(&in.News[i]), 0, 1<<30)
	}
	return len([]rune(b.String()))
}

// reasons say why something came.
var reasons = map[wire.Why]string{
	"sent": "sent to you", "answered": "answers you", "named": "names you", "keeps": "lies in what is yours",
	"follows": "you follow this", "added": "added to what you had", wordPath: "new where you work",
	"changed": "changed since you had it", "takenback": "taken back since you had it",
}

func reason(n *wire.News) string {
	words := reasons[n.Why]
	if n.Woke {
		words = strings.TrimPrefix(words+", woke you", ", ")
	}
	return words
}
