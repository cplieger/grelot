package cli

import (
	"context"
	"fmt"
	"slices"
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
// has printed. What was not confirmed comes again. What a page holds
// is read together, or not at all.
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
	if *again { // the last page is there already
		wait = 0
	}
	in, err := r.waited(ctx, r.Now().Add(time.Duration(wait)), *again)
	if err != nil {
		return err
	}
	show := func(r *run) { r.showInbox(in, *again) }
	if r.asJSON {
		show = func(r *run) { r.inboxJSON(in) }
	}
	if !*again {
		if err := r.fits(ctx, in, show); err != nil {
			return err
		}
	}
	show(r)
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

// fits asks for a page again, smaller, until the tool can take it. What is longer all the same is
// refused, for it would count as read.
func (r *run) fits(ctx context.Context, in *wire.Inbox, show func(*run)) error {
	for bytes := pageBytes / 2; len(in.News) > 1 && r.length(show) > r.room() && bytes >= pageLeast; bytes /= 2 {
		c := get("/api/inbox", "bytes", strconv.Itoa(bytes))
		*in = wire.Inbox{}
		if _, err := r.ask(ctx, c, in); err != nil {
			return err
		}
	}
	if in.Page == "" || r.length(show) <= r.room()+roomBeside {
		return nil
	}
	return fmt.Errorf("what is new is longer than your tool takes, so nothing is printed, and nothing counts as read. Run %s without --json, or look with %s",
		r.toRun("", cmdInbox), r.toRun("", "show", digits(int64(in.News[0].Item.ID))))
}

// waited asks for the inbox until something is new that wakes, or the time is over.
func (r *run) waited(ctx context.Context, until time.Time, again bool) (*wire.Inbox, error) {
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
		if _, err := r.ask(ctx, c, &in); err != nil {
			return nil, err
		}
		if len(in.News) > 0 && in.News[0].Woke || !r.Now().Before(until) {
			return &in, nil
		}
	}
}

// inboxJSON prints a page as JSON. One text that is too long alone is cut, and more is the
// command for the rest.
func (r *run) inboxJSON(given *wire.Inbox) {
	in := *given // which is measured first and printed then
	in.News = slices.Clone(in.News)
	page := struct {
		More string `json:"more,omitempty"`
		*wire.Inbox
	}{Inbox: &in}
	show := func(r *run) { _ = r.outJSON(page) } // what is lost is asked for behind it
	for room := r.room(); room > 0 && len(in.News) == 1 && r.length(show) > r.room(); room /= 2 {
		i := &in.News[0].Item
		lines, title := linesOf(i)
		n := max(fitting(lines, room), title+1)
		i.Text, page.More = strings.Join(lines[title:n], "\n"), strings.Trim(r.more(i.ID, moreLine, n), "`")
	}
	show(r)
}

func (r *run) showInbox(in *wire.Inbox, again bool) {
	r.status(in.Status)
	if len(in.News) == 0 {
		r.out.say("%s", map[bool]string{true: "There is no last page.", false: "Nothing is new."}[again])
		return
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
		r.out.say("There is more, %s: %s", fresh(&wire.Status{New: in.Left.New, Waking: in.Left.Waking}), r.toRun("", cmdInbox))
	}
}

var reasons = map[wire.Why]string{
	"sent": "sent to you", "answered": "answers you", "named": "names you", "keeps": "lies in what is yours",
	"follows": "you follow this", "added": "added to what you had", wordPath: "new where you work",
	"changed": "changed since you had it", "takenback": "taken back since you had it", "given": "yours now",
	"givenon": "given on by somebody else", "moved": "put somewhere else by somebody", "dropped": "dropped since you had it",
	"owns": "it has work of yours in it", "starts": "yours, and it can start now", "needdone": "what your work needed is done", "needdropped": "dropped, and your work needs it",
	"finishes": "the last work in it is finished", "opened": "it was finished and is open again", "frees": "free, and nobody has taken it", "unkept": "unfinished, and nobody has it",
	"asks": "you are asked", "counted": "one of the answers you wait for", "allanswered": "all have answered", "enoughanswered": "as many have answered as you wanted", "ended": "its time is over", "closed": "it is closed",
}

func reason(n *wire.News) string {
	words := reasons[n.Why]
	if slices.Contains([]wire.Why{"finishes", "allanswered", "ended"}, n.Why) {
		words += fmt.Sprintf(": say what came of it with `grelot done %d '<what came of it>'`", n.Item.ID)
	}
	if n.Woke {
		words = strings.TrimPrefix(words+", woke you", ", ")
	}
	return words
}
