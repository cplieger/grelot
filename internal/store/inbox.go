//go:build linux

package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cplieger/bolttable"
)

// Inbox page sizes: a limit of 0 takes the default.
const (
	defaultInboxLimit = 20
	maxInboxLimit     = 100
	// maxPageText ends a page before the entry that would take its printed
	// text past it: a host shows its agent about 30,000 characters of a
	// command's output, and what it cuts off would be marked read.
	maxPageText = 20_000
)

// Entry is one delivery, or in history one of the reader's own posts, as
// its reader sees it. A post or card carries its message and sender; an
// event carries only Text. Relation is computed at the read from the
// message's sender snapshot and the reader's where, so it outlives the
// sender.
type Entry struct {
	PostedAt time.Time
	Written  time.Time
	ReadAt   time.Time
	Kind     string
	Subject  string
	Body     string
	Text     string
	// ThreadPath is a path thread's or a card's path; Matched is the
	// reader's work path or follow that a path post matched.
	ThreadPath string
	Matched    string
	From       string
	Host       string
	OS         string
	Arch       string
	Relation   string
	// Via is the delegate handle of a parent's copy.
	Via     string
	Seq     uint64
	Message uint64
	Thread  uint64
	Wake    bool
	// Truncated is a history entry whose Body was cut to its first line.
	Truncated bool
}

// Counts are deliveries by kind. Cards, a delegate's copies and QuietPath,
// the path posts addressed to other identities, are quiet; every other
// kind wakes.
type Counts struct {
	Direct, Path, Announce, Identity, Reservation, Receipts, Cards, Copies, QuietPath int
}

func (c *Counts) add(d *deliveryRow) { c.bump(d, 1) }

// bump adds n to d's kind.
func (c *Counts) bump(d *deliveryRow, n int) {
	if d.Via != "" {
		c.Copies += n
		return
	}
	switch d.Kind {
	case kindDirect:
		c.Direct += n
	case kindPath:
		if d.Quiet {
			c.QuietPath += n
		} else {
			c.Path += n
		}
	case kindAnnounce:
		c.Announce += n
	case kindIdentityExpiring:
		c.Identity += n
	case kindReservationGranted, kindReservationExpiring, kindReservationExpired:
		c.Reservation += n
	case kindReceiptsComplete, kindReceiptsDue:
		c.Receipts += n
	case kindJoin, kindLeft:
		c.Cards += n
	}
}

// Wake counts the deliveries that wake an agent.
func (c Counts) Wake() int {
	return c.Direct + c.Path + c.Announce + c.Identity + c.Reservation + c.Receipts
}

// Total counts every delivery, quiet ones included.
func (c Counts) Total() int { return c.Wake() + c.Cards + c.Copies + c.QuietPath }

// wakes reports whether d falls in a count Wake includes, so a kind no
// count names neither wakes nor counts.
func (d *deliveryRow) wakes() bool {
	var c Counts
	c.bump(d, 1)
	return c.Wake() == 1
}

// Page is an inbox fetch: the oldest unread deliveries, and Unread, every
// delivery past read, the page's included. Token names the identity that
// read the page, for its ack; it is empty on a page with no entries.
// Unacked is Status.Unacked as it stood before this page was served;
// Identity and Parent are Status's as the page's transaction saw them, so
// its status line is one snapshot.
type Page struct {
	Token    string
	Entries  []Entry
	Identity Identity
	Unread   Counts
	Parent   uint64
	Unacked  bool
}

// Acked is what an ack answers: the read cursor and the deliveries still
// past it. Count is how many deliveries the ack passed and Oldest the
// earliest of their write times, zero when it passed none.
type Acked struct {
	Oldest   time.Time
	Identity Identity
	Left     Counts
	Read     uint64
	Count    int
}

// Held is what a hook's hold answers: the deliveries past read and shown,
// and shown as the hold left it.
type Held struct {
	Identity Identity
	Counts   Counts
	Shown    uint64
}

// Inbox returns up to limit of c's unexpired deliveries past read, fewer
// when their text passes maxPageText, oldest first, and moves no cursor:
// the caller acks what it printed. It records the page's highest seq as
// served, in the same write that clears ended and refreshes last_seen, and
// commits only when one of them moves.
// Page.Unacked is read before served moves.
// Refusals: KindInvalid for a limit outside 0 to maxInboxLimit; KindGone
// for a session with no live identity.
func (s *Store) Inbox(ctx context.Context, c Caller, limit int) (Page, error) {
	limit, err := inboxLimit(limit)
	if err != nil {
		return Page{}, err
	}
	out, write, err := s.inboxRead(ctx, c, limit)
	if err != nil || !write {
		return out, err
	}
	return s.inboxServe(ctx, c, limit, false)
}

// Woken is Inbox when a wake delivery is past read in the transaction
// that serves the page; with none it serves nothing and reports false.
func (s *Store) Woken(ctx context.Context, c Caller, limit int) (Page, bool, error) {
	limit, err := inboxLimit(limit)
	if err != nil {
		return Page{}, false, err
	}
	out, write, err := s.inboxRead(ctx, c, limit)
	if err == nil && write && out.Unread.Wake() > 0 {
		out, err = s.inboxServe(ctx, c, limit, true)
	}
	if err != nil || out.Unread.Wake() == 0 {
		return Page{}, false, err
	}
	return out, true, nil
}

// inboxLimit is limit as a page size: 0 takes the default, and one
// outside 0 to maxInboxLimit is KindInvalid.
func inboxLimit(limit int) (int, error) {
	switch {
	case limit == 0:
		return defaultInboxLimit, nil
	case limit < 0 || limit > maxInboxLimit:
		return 0, refuse(KindInvalid, fmt.Sprintf("the inbox limit must be 1 to %d", maxInboxLimit))
	}
	return limit, nil
}

// Pending counts c's deliveries past read and records the request as
// Inbox does, clearing ended and refreshing last_seen, but serves no page:
// served does not move. It refuses what Inbox with limit would.
func (s *Store) Pending(ctx context.Context, c Caller, limit int) (Counts, error) {
	var out Counts
	if _, err := inboxLimit(limit); err != nil {
		return out, err
	}
	out, write, err := s.pendingRead(ctx, c)
	if err != nil || !write {
		return out, err
	}
	return s.pendingWrite(ctx, c)
}

// pendingRead counts c's deliveries past read and reports whether
// recording the request must write: last_seen is due.
func (s *Store) pendingRead(ctx context.Context, c Caller) (Counts, bool, error) {
	var out Counts
	write := false
	err := s.read(ctx, func(r *bolttable.ReadTx) error {
		now := s.now()
		me, err := s.liveFor(r, c, now)
		if err != nil {
			return err
		}
		u, err := s.pastRead(r, &me, now)
		out = u.Counts
		if write = seenDue(&me, now); !write {
			s.noteSeen(me.ID, now)
		}
		return err
	})
	return out, write, err
}

// pendingWrite counts c's deliveries past read again in the write that
// refreshes last_seen.
func (s *Store) pendingWrite(ctx context.Context, c Caller) (Counts, error) {
	var out Counts
	err := s.update(ctx, func(w *wtx) error {
		me, err := w.liveAs(c)
		if err != nil {
			return err
		}
		changed := w.seen(&me)
		u, err := w.s.pastRead(w.r, &me, w.now)
		if err != nil {
			return err
		}
		out = u.Counts
		if !changed {
			return errUnchanged
		}
		return w.s.t.identities.table.Put(w.tx, me.ID, &me)
	})
	if errors.Is(err, errUnchanged) {
		err = nil
	}
	return out, err
}

// inboxRead reads c's page and reports whether serving it must write:
// served or last_seen moves. A page that needs no write gets its token.
func (s *Store) inboxRead(ctx context.Context, c Caller, limit int) (Page, bool, error) {
	var out Page
	write := false
	err := s.read(ctx, func(r *bolttable.ReadTx) error {
		now := s.now()
		me, err := s.liveFor(r, c, now)
		if err != nil {
			return err
		}
		if out, err = s.page(r, &me, limit, now); err != nil {
			return err
		}
		if out.Unacked, err = s.unacked(r, &me, now); err != nil {
			return err
		}
		out.Identity, out.Parent = s.view(&me), me.Parent
		if write = seenDue(&me, now) || out.top() > me.Served; !write {
			s.noteSeen(me.ID, now)
			out.Token = pageToken(&me, &out)
		}
		return nil
	})
	return out, write, err
}

// inboxServe reads c's page again in the write that records its highest
// seq as served and refreshes last_seen; with woken it writes nothing
// when no wake delivery is past read.
func (s *Store) inboxServe(ctx context.Context, c Caller, limit int, woken bool) (Page, error) {
	var out Page
	err := s.update(ctx, func(w *wtx) error {
		me, err := w.liveAs(c)
		if err != nil {
			return err
		}
		// liveFor's copy carries a delegate's parent's where, which the
		// entries' relations need and the stored row must not keep.
		view, err := w.s.liveFor(w.r, c, w.now)
		if err != nil {
			return err
		}
		if out, err = w.s.page(w.r, &view, limit, w.now); err != nil {
			return err
		}
		if woken && out.Unread.Wake() == 0 {
			return errUnchanged
		}
		if out.Unacked, err = w.s.unacked(w.r, &me, w.now); err != nil {
			return err
		}
		changed := w.seen(&me)
		changed = serve(&me, &out) || changed
		view.Ended, view.Lease = me.Ended, me.Lease
		out.Identity, out.Parent = w.s.view(&view), me.Parent
		if !changed {
			return errUnchanged
		}
		return w.s.t.identities.table.Put(w.tx, me.ID, &me)
	})
	if errors.Is(err, errUnchanged) {
		err = nil
	}
	return out, err
}

// serve records out's highest seq as me's served, with the row's page
// nonce on its first page, and sets out's token; it reports whether served
// moved.
func serve(me *identityRow, out *Page) bool {
	moved := false
	if top := out.top(); top > me.Served {
		me.Served, moved = top, true
		if me.PageNonce == "" {
			me.PageNonce = newPageNonce()
		}
	}
	out.Token = pageToken(me, out)
	return moved
}

// errUnchanged rolls back a write a concurrent request already made, so it
// commits nothing.
var errUnchanged = errors.New("store: nothing to write")

// page reads up to limit of me's unexpired deliveries past read, and at
// most maxPageText of them unless the first alone is longer.
func (s *Store) page(r *bolttable.ReadTx, me *identityRow, limit int, now time.Time) (Page, error) {
	var out Page
	u, err := s.pastRead(r, me, now)
	if err != nil {
		return out, err
	}
	out.Unread = u.Counts
	text := 0
	err = s.scanUnread(r, me.ID, me.Read, now, func(d *deliveryRow) error {
		if len(out.Entries) == limit {
			return errScanDone
		}
		e, eerr := s.entry(r, me, d)
		text += e.printed()
		if eerr == nil && len(out.Entries) > 0 && text > maxPageText {
			return errScanDone
		}
		out.Entries = append(out.Entries, e)
		return eerr
	})
	if errors.Is(err, errScanDone) {
		err = nil
	}
	return out, err
}

// printed is about how much text the client prints for e: its fields, some
// 200 characters around them, and 4 before each line of its body.
func (e *Entry) printed() int {
	return 200 + len(e.ThreadPath) + len(e.From) + len(e.Host) + len(e.Via) + len(e.Subject) + len(e.Text) +
		len(e.Body) + 4*strings.Count(e.Body, "\n")
}

// top is the page's highest seq, 0 for an empty page.
func (p *Page) top() uint64 {
	var seq uint64
	for i := range p.Entries {
		seq = max(seq, p.Entries[i].Seq)
	}
	return seq
}

// pageToken is the token of p as me read it.
func pageToken(me *identityRow, p *Page) string {
	if len(p.Entries) == 0 {
		return ""
	}
	return rowToken(me)
}

// rowToken is the page token of every page me is served.
func rowToken(me *identityRow) string { return fmt.Sprintf("%d.%s", me.ID, me.PageNonce) }

// newPageNonce is a random identityRow.PageNonce.
func newPageNonce() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error.
	return hex.EncodeToString(b)
}

// entry is d as me reads it.
func (s *Store) entry(r *bolttable.ReadTx, me *identityRow, d *deliveryRow) (Entry, error) {
	e := Entry{
		Written: d.Written, ReadAt: d.ReadAt, Kind: d.Kind, Text: d.Text, Matched: d.Path,
		Seq: d.Seq, Message: d.Message, Thread: d.Thread, Via: d.Via, Wake: d.wakes(),
	}
	if d.Message == 0 {
		return e, nil
	}
	m, found, err := s.t.messages.table.Get(r, pairKey(d.Thread, d.Message))
	if err != nil {
		return e, err
	}
	if !found {
		// A delivery expires with its message and a thread no earlier than
		// its last message, so an unexpired delivery always has one.
		return e, fmt.Errorf("store: delivery %d of identity %d names message %d, which is gone", d.Seq, d.Agent, d.Message)
	}
	fillMessage(&e, me, &m)
	return e, nil
}

// fillMessage sets e's message fields from m as me reads it.
func fillMessage(e *Entry, me *identityRow, m *messageRow) {
	e.PostedAt, e.Subject, e.Body, e.ThreadPath = m.PostedAt, m.Subject, m.Body, m.Path
	e.From, e.Host, e.OS, e.Arch = m.SenderName, m.Host, m.OS, m.Arch
	e.Relation = party{where: me.Where, id: me.ID}.relationTo(party{where: m.Where, id: m.Sender}, m.Path)
}

// whyPageIdentity is the Why of an ack whose page token names another
// identity than the caller's.
const whyPageIdentity = "page_identity"

// checkPageToken refuses a set token that is not a page token of me's:
// KindConflict, Why page_identity.
func checkPageToken(me *identityRow, token string) error {
	if token == "" || (me.PageNonce != "" && token == rowToken(me)) {
		return nil
	}
	return &Error{
		Kind: KindConflict, Why: whyPageIdentity,
		Msg: "this inbox page was served to another identity, so nothing was marked read: read the inbox again",
	}
}

// Ack moves c's read cursor to max(read, upto), never past its
// highest seq, stamps read_at on each delivery it passes and records the
// range as last_page; a stale upto changes nothing. A token, when set, is
// the acked page's Page.Token: one that names another identity than c's
// is KindConflict (Why page_identity) and moves nothing. A session with
// no live identity is KindGone.
func (s *Store) Ack(ctx context.Context, k Keyed, c Caller, upto uint64, token string) (Acked, bool, error) {
	return keyed(ctx, s, k, func(w *wtx) (Acked, error) {
		var out Acked
		me, err := w.liveAs(c)
		if err != nil {
			return Acked{}, err
		}
		if terr := checkPageToken(&me, token); terr != nil {
			return Acked{}, terr
		}
		if aerr := w.advanceRead(&me, upto, &out); aerr != nil {
			return Acked{}, aerr
		}
		w.touch(&me)
		if err := s.t.identities.table.Put(w.tx, me.ID, &me); err != nil {
			return Acked{}, err
		}
		v, verr := w.viewOf(&me)
		if verr != nil {
			return Acked{}, verr
		}
		out.Identity, out.Read = v, me.Read
		u, perr := s.pastRead(w.r, &me, w.now)
		out.Left = u.Counts
		return out, perr
	})
}

// advanceRead moves me's read to upto, never past its highest seq, and
// records the range as last_page and what it passed in out; a stale upto
// changes nothing.
func (w *wtx) advanceRead(me *identityRow, upto uint64, out *Acked) error {
	to := min(upto, me.Seq)
	if to <= me.Read {
		return nil
	}
	from := me.Read + 1
	rows, err := w.stampRead(me, to)
	if err != nil {
		return err
	}
	if len(rows) > 0 {
		from, out.Count, out.Oldest = rows[0].Seq, len(rows), rows[0].Written
	}
	me.LastPage = seqRange{From: from, To: to}
	w.wake(me.ID)
	return nil
}

// stampRead moves me's read to to, sets read_at on the unexpired
// deliveries it passes, takes me out of each receipt watch they name, and
// returns them in seq order.
func (w *wtx) stampRead(me *identityRow, to uint64) ([]deliveryRow, error) {
	rows, err := w.passRead(me, to)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].ReadAt = w.now
		if err := w.s.t.deliveries.table.Put(w.tx, pairKey(me.ID, rows[i].Seq), &rows[i]); err != nil {
			return nil, err
		}
		if err := w.leaveWatch(rows[i].Watch, me, exitRead); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// Hold counts c's deliveries past max(read, shown) and, when one of
// them wakes, advances shown to the highest seq, so the next hold shows
// only what commits after this one; cards alone advance nothing, and wait
// for the next hold that shows a wake event. It never moves read, and
// commits only when shown moves or seenDue asks for a write. A session with no live identity is
// KindGone.
func (s *Store) Hold(ctx context.Context, c Caller) (Held, error) {
	var out Held
	write := false
	err := s.read(ctx, func(r *bolttable.ReadTx) error {
		now := s.now()
		me, err := s.liveFor(r, c, now)
		if err != nil {
			return err
		}
		if out, _, err = s.held(r, &me, now); err != nil {
			return err
		}
		if write = seenDue(&me, now) || out.Counts.Wake() > 0; !write {
			s.noteSeen(me.ID, now)
			out.Identity = s.view(&me)
		}
		return nil
	})
	if err != nil || !write {
		return out, err
	}
	err = s.update(ctx, func(w *wtx) error {
		var herr error
		out, herr = w.hold(c)
		return herr
	})
	return out, err
}

// hold is Hold's write: it advances shown and, when no nudge is
// outstanding, records what it showed as the nudge.
func (w *wtx) hold(c Caller) (Held, error) {
	me, err := w.liveAs(c)
	if err != nil {
		return Held{}, err
	}
	out, shown, err := w.s.held(w.r, &me, w.now)
	if err != nil {
		return out, err
	}
	w.seen(&me)
	if shown.count > 0 && me.Parent == 0 && me.Read >= me.Nudged {
		// What a hold shows inside the turn is the nudge, so no push or
		// watcher sends it; the re-nudge still covers an unread one.
		w.recordNudge(&me, &Nudge{Seq: shown.newest, Oldest: shown.oldest, Attempt: 1}, nudgeByHook)
	}
	if out.Identity, err = w.viewOf(&me); err != nil {
		return out, err
	}
	return out, w.s.t.identities.table.Put(w.tx, me.ID, &me)
}

// held counts me's deliveries past max(read, shown) and, when one of them
// wakes, advances me's shown to its highest seq. shown is the wake
// deliveries among them.
func (s *Store) held(r *bolttable.ReadTx, me *identityRow, now time.Time) (out Held, shown wakeBatch, err error) {
	err = s.scanUnread(r, me.ID, max(me.Read, me.Shown), now, func(d *deliveryRow) error {
		out.Counts.add(d)
		shown.add(d)
		return nil
	})
	if shown.count > 0 {
		me.Shown = me.Seq
	}
	out.Shown = me.Shown
	return out, shown, err
}

// scanUnread calls fn, in seq order, for each of identity id's unexpired
// deliveries past after. fn must not write the deliveries table.
func (s *Store) scanUnread(r *bolttable.ReadTx, id, after uint64, now time.Time, fn func(*deliveryRow) error) error {
	return s.t.deliveries.table.Scan(r, bolttable.Range{Prefix: be64(id), From: pairKey(id, after+1)},
		func(_ []byte, d *deliveryRow) (bool, error) {
			if d.Lease.due(now) {
				return true, nil
			}
			return true, fn(d)
		})
}
