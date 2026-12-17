package product

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// Post resolves p's names and its about's root and commits the post with
// its deliveries, its read-receipt watch and, on an agent's first root in
// a path thread none of its rows match, its follow hint, in one write; a
// ballot that brings its poll to the ballot count writes the poll's
// poll_reached post in the same write. A sender that is not live is
// store.ErrNotFound; a To that names nobody a *store.UnknownNameError; a
// root that refuses the comment a *store.RootError.
func (s *Messages) Post(ctx context.Context, p *store.PostWrite) (store.Posted, error) {
	var out store.Posted
	err := s.f.update(ctx, func(tx *bolttable.Tx) error {
		var err error
		out, err = postIn(tx, p)
		return err
	})
	return out, err
}

func postIn(tx *bolttable.Tx, p *store.PostWrite) (store.Posted, error) {
	r, now := tx.Read(), nowOf(tx)
	sender, err := postSender(r, p, now)
	if err != nil {
		return store.Posted{}, err
	}
	var out store.Posted
	res := resolver{r: r, now: now, out: &out}
	m := postRow{
		At: now, Subject: p.Subject, Body: p.Body, Wake: p.Wake, About: rule.AboutNone, Choice: p.Choice, Kind: p.Target.Kind,
		Sender: sender.id, Parent: sender.Parent, SecretWarned: p.SecretWarned,
	}
	root, err := res.placeOf(&m, p)
	if err != nil {
		return store.Posted{}, err
	}
	named, err := res.all(p.Names)
	if err != nil {
		return store.Posted{}, err
	}
	readers, everyone, err := res.readers(p.NotifyRead)
	if err != nil {
		return store.Posted{}, err
	}
	author, err := authorOf(r, root)
	if err != nil {
		return store.Posted{}, err
	}
	w, err := writeMessage(tx, &m, named, author)
	if err != nil {
		return store.Posted{}, err
	}
	if len(p.NotifyRead) > 0 {
		if everyone {
			readers = w.recipients
		}
		if werr := receiptWatches.Insert(tx, w.key, &watchRow{By: now.Add(p.By), Who: sortedIDs(readers), Sender: sender.id}); werr != nil {
			return store.Posted{}, werr
		}
	}
	return answerPost(tx, &m, &w, root, author, &out)
}

// answerPost writes what a post m answers after its deliveries, its
// follow hint or a comment's root count and poll_reached post, and fills
// out.
func answerPost(tx *bolttable.Tx, m *postRow, w *written, root *resolved, author int64, out *store.Posted) (store.Posted, error) {
	r, now, sender := tx.Read(), nowOf(tx), m.Sender
	var err error
	if out.FollowHint, err = followHint(tx, m, sender, w.subs); err != nil {
		return store.Posted{}, err
	}
	if root != nil {
		if cerr := commented(tx, root, author, sender, out); cerr != nil {
			return store.Posted{}, cerr
		}
	}
	if out.Message, err = render(r, sender, now, w.key, m); err != nil {
		return store.Posted{}, err
	}
	if sender != int64(userID) {
		out.RetractBy = now.Add(store.RetractWindow)
	}
	out.Names, err = namedOf(r, renamedIDs(out.Renamed), now)
	return *out, err
}

// postSender is p's live sender.
func postSender(r *bolttable.ReadTx, p *store.PostWrite, now time.Time) (keyed, error) {
	sender, found, err := identityAt(r, int64(p.Sender))
	switch {
	case err != nil:
		return keyed{}, err
	case !found || !sender.live(now):
		return keyed{}, store.ErrNotFound
	}
	return sender, nil
}

// resolver resolves the names one post spells, in its transaction, an old
// name in its window included, recording each old name and unmatched one
// on out in request order.
type resolver struct {
	now time.Time
	r   *bolttable.ReadTx
	out *store.Posted
}

// placeOf sets m's place: a root's from p's target, with its poll, and a
// comment's from the root its about resolves to, which it answers; a
// ballot is checked against its poll.
func (res *resolver) placeOf(m *postRow, p *store.PostWrite) (*resolved, error) {
	if p.About.Kind == rule.AboutNone {
		if err := res.place(m, p); err != nil {
			return nil, err
		}
		var err error
		m.Poll, err = pollRowOf(res.r, p.Poll, m.Kind, res.now)
		return nil, err
	}
	if p.Poll != nil {
		return nil, errors.New("product: a poll is a root")
	}
	root, err := resolveRoot(res.r, p.About, m.Sender, false)
	if err != nil {
		return nil, err
	}
	switch {
	case root.Kind == rule.AboutPoll:
		if err := checkBallot(res.r, &root, m.Sender, p.Choice, res.now); err != nil {
			return nil, err
		}
	case p.Choice != "":
		return nil, store.ErrChoiceNotBallot
	}
	m.About, m.Root, m.Kind, m.Path = root.Kind, root.ID, root.Row.Kind, root.Row.Path
	return &root, nil
}

// pollRowOf is the poll pw opens in a kind thread at now, nil for none; a
// task link names a task in work.
func pollRowOf(r *bolttable.ReadTx, pw *store.PollWrite, kind rule.ThreadKind, now time.Time) (*pollRow, error) {
	if pw == nil {
		return nil, nil
	}
	if kind != rule.ThreadPath && kind != rule.ThreadAnnounce {
		return nil, fmt.Errorf("product: a poll in a %s thread", kind)
	}
	if pw.Task != 0 {
		if _, err := taskRoot(r, int64(pw.Task)); err != nil {
			return nil, err
		}
	}
	return &pollRow{ClosesAt: now.Add(pw.ClosesIn), Options: slices.Clone(pw.Options), BallotCount: pw.BallotCount, Task: int64(pw.Task)}, nil
}

// authorOf is root's author, 0 for a root with none: a server root, or a
// sender since retired.
func authorOf(r *bolttable.ReadTx, root *resolved) (int64, error) {
	if root == nil || root.Row.Sender == 0 {
		return 0, nil
	}
	_, found, err := identities.Get(r, root.Row.Sender)
	if err != nil || !found {
		return 0, err
	}
	return root.Row.Sender, nil
}

// commented answers a comment's root count and whether its sender follows
// or wrote the root, and writes the poll_reached post of a ballot that
// brings its poll to the ballot count.
func commented(tx *bolttable.Tx, root *resolved, author, sender int64, out *store.Posted) error {
	r := tx.Read()
	n, err := commentCount(r, root.Kind, root.ID)
	if err != nil {
		return err
	}
	out.Comments = n
	if out.Following, err = follows(r, sender, root.Kind, root.ID); err != nil {
		return err
	}
	out.Following = out.Following || root.Row.Sender == sender
	if p := root.Row.Poll; p != nil && rule.Reached(n-1, n, p.BallotCount, p.Reached) {
		return pollReached(tx, root, author, n)
	}
	return nil
}

// pollReached marks root's ballot count reached and writes its
// poll_reached post to its author, with the count and the tally.
func pollReached(tx *bolttable.Tx, root *resolved, author int64, n int) error {
	counts, err := tally(tx.Read(), root.ID, root.Row.Poll.Options)
	if err != nil {
		return err
	}
	root.Row.Poll.Reached = true
	if uerr := posts.UpdateExisting(tx, root.ID, &root.Row); uerr != nil {
		return uerr
	}
	m := postRow{
		At: nowOf(tx), Wake: rule.WakeNone, About: rule.AboutPoll, Root: root.ID, Kind: root.Row.Kind, Path: root.Row.Path,
		Status: rule.StatusPollReached, Count: n, Counts: countRows(counts),
	}
	_, err = writeMessage(tx, &m, nil, author)
	return err
}

func countRows(cs []rule.OptionCount) []countRow {
	out := make([]countRow, len(cs))
	for i, c := range cs {
		out[i] = countRow{Option: c.Option, Count: c.Count}
	}
	return out
}

func renamedIDs(rs []store.Renamed) []ids.Identity {
	out := make([]ids.Identity, len(rs))
	for i := range rs {
		out[i] = rs[i].Now
	}
	return out
}

func (res *resolver) one(n ids.Name) (id int64, found bool, err error) {
	who, old, found, err := resolveName(res.r, n, res.now, false)
	if old {
		res.out.Renamed = append(res.out.Renamed, store.Renamed{Name: n, Now: who})
	}
	return int64(who), found, err
}

// place sets m's thread place from p's target, resolving a direct post's
// To.
func (res *resolver) place(m *postRow, p *store.PostWrite) error {
	switch p.Target.Kind {
	case rule.ThreadPath:
		m.Path = p.Target.Path
	case rule.ThreadDirect:
		to, found, err := res.one(p.To)
		if err != nil {
			return err
		}
		if !found {
			return &store.UnknownNameError{Name: p.To}
		}
		m.Direct = to
	case rule.ThreadAnnounce:
	case rule.ThreadCards:
		return fmt.Errorf("product: no agent posts to a %s thread", p.Target.Kind)
	}
	return nil
}

func (res *resolver) all(ns []ids.Name) ([]int64, error) {
	var out []int64
	for _, n := range ns {
		id, found, err := res.one(n)
		switch {
		case err != nil:
			return nil, err
		case !found:
			res.out.Unmatched = append(res.out.Unmatched, n)
		default:
			out = append(out, id)
		}
	}
	return out, nil
}

// readers resolves a read receipt's names; rule.Everyone asks it of every
// recipient.
func (res *resolver) readers(ns []ids.Name) (who []int64, everyone bool, err error) {
	rest := slices.DeleteFunc(slices.Clone(ns), func(n ids.Name) bool { return n == rule.Everyone })
	who, err = res.all(rest)
	return who, len(rest) < len(ns), err
}

// written is what writeMessage wrote: the message's key, every recipient
// it delivered to (a parent's copy included) and the subscription rows it
// matched.
type written struct {
	key        msgKey
	recipients []int64
	subs       []rule.Subscription
}

// writeMessage gives m its thread, id and seq, and writes it with one
// delivery per recipient rule.Audience computes and a quiet copy to each
// recipient delegate's parent that is not itself reached. named are the
// identities a names wake resolved to; author is a comment's root author.
func writeMessage(tx *bolttable.Tx, m *postRow, named []int64, author int64) (written, error) {
	r, now := tx.Read(), nowOf(tx)
	thread, err := threadOf(tx, &threadRow{Created: now, Kind: m.Kind, Path: m.Path, A: min(m.Sender, m.Direct), B: max(m.Sender, m.Direct)})
	if err != nil {
		return written{}, err
	}
	m.Thread = thread
	w := written{key: msgKey{Table: tablePosts}}
	table, name := posts, "grelot.posts"
	if m.Kind == rule.ThreadAnnounce && m.About == rule.AboutNone && m.Poll == nil {
		w.key.Table, table, name = tableAnnouncements, announcements, "grelot.announcements"
	}
	if w.key.ID, err = nextID(tx, table, name); err != nil {
		return written{}, err
	}
	seq, err := nextID(tx, deliveries, "message seq")
	if err != nil {
		return written{}, err
	}
	m.Seq = uint64(seq) //nolint:gosec // G115: nextID answers 1 to ids.Max.
	if w.subs, err = audienceRows(r, m, now); err != nil {
		return written{}, err
	}
	ds, err := audience(r, m, named, author, w.subs)
	if err != nil {
		return written{}, err
	}
	if err := deliver(tx, &w, ds, m); err != nil {
		return written{}, err
	}
	if err := table.Insert(tx, w.key.ID, m); err != nil {
		return written{}, err
	}
	return w, markThread(tx, thread, m.Path)
}

// audience is m's deliveries over the rows subs it matched.
func audience(r *bolttable.ReadTx, m *postRow, named []int64, author int64, subs []rule.Subscription) ([]rule.Delivery, error) {
	rp := rule.Post{
		Kind: m.Kind, About: m.About, Path: string(m.Path), Thread: strconv.FormatInt(m.Thread, 10), Wake: m.Wake,
		Status: m.Status, Names: named, Sender: m.Sender, Direct: m.Direct, Opens: len(m.Opens), Server: m.Status != "",
	}
	if m.About != rule.AboutNone {
		rp.Root, rp.Author = itoa(m.Root), author
	}
	if rp.Server {
		rp.Sender = m.Actor
	}
	if m.Kind == rule.ThreadAnnounce && m.About == rule.AboutNone {
		var err error
		if rp.Members, err = everyIdentity(r); err != nil {
			return nil, err
		}
	}
	return rule.Audience(&rp, subs)
}

// deliver writes ds and the parents' copies they owe.
func deliver(tx *bolttable.Tx, w *written, ds []rule.Delivery, m *postRow) error {
	reached := make(map[int64]bool, len(ds))
	for _, d := range ds {
		reached[d.Who] = true
		w.recipients = append(w.recipients, d.Who)
	}
	for _, d := range ds {
		k := deliveryKey{msgKey: w.key, Who: d.Who}
		if err := deliveries.Insert(tx, k, &deliveryRow{Seq: m.Seq, Thread: m.Thread, Woken: d.Woken}); err != nil {
			return err
		}
		row, found, err := identities.Get(tx.Read(), d.Who)
		if err != nil {
			return err
		}
		parent := row.Parent
		if !found || parent == 0 || reached[parent] || parent == m.Sender {
			continue
		}
		reached[parent] = true
		w.recipients = append(w.recipients, parent)
		k = deliveryKey{msgKey: w.key, Who: parent}
		if err := deliveries.Insert(tx, k, &deliveryRow{Seq: m.Seq, Thread: m.Thread, Via: d.Who}); err != nil {
			return err
		}
	}
	return nil
}

// threadOf is the id of the thread at want's place, written at its first
// post. A threads_by_place hit counts once Row confirms its thread row
// still produces it; a dangling or stale entry is the store's fault.
func threadOf(tx *bolttable.Tx, want *threadRow) (int64, error) {
	if want.Kind != rule.ThreadDirect {
		want.A, want.B = 0, 0
	}
	r := tx.Read()
	hit, found, err := threadsByPlace.Lookup(r, placeKey(want))
	if err == nil && found {
		_, found, err = threadsByPlace.Row(r, hit)
	}
	if err != nil || found {
		return hit.RowKey, err
	}
	id, err := nextID(tx, threads, "grelot.threads")
	if err != nil {
		return 0, err
	}
	return id, threads.Insert(tx, id, want)
}

// markThread names the thread and its path and every path above it in
// tx's change.
func markThread(tx *bolttable.Tx, thread int64, p ids.WorkPath) error {
	if err := tx.Mark("thread:" + strconv.FormatInt(thread, 10)); err != nil {
		return err
	}
	if p == "" {
		return nil
	}
	for _, a := range ancestors(p) {
		if err := tx.Mark("path:" + string(a)); err != nil {
			return err
		}
	}
	return nil
}

// audienceRows reads the subscription rows a post m can match: its path's
// rows at and above it, its thread's rows and a comment's root rows. A
// hold row counts only while its holder holds a reservation on its path.
func audienceRows(r *bolttable.ReadTx, m *postRow, now time.Time) ([]rule.Subscription, error) {
	targets := []rule.Target{{Kind: rule.TargetThread, Key: strconv.FormatInt(m.Thread, 10)}}
	switch m.About {
	case rule.AboutTask:
		targets = append(targets, rule.Target{Kind: rule.TargetTask, Key: itoa(m.Root)})
	case rule.AboutPost, rule.AboutPoll:
		targets = append(targets, rule.Target{Kind: rule.TargetPost, Key: itoa(m.Root)})
	case rule.AboutNone:
	}
	if m.Kind == rule.ThreadPath {
		for _, a := range ancestors(m.Path) {
			targets = append(targets, rule.Target{Kind: rule.TargetPath, Key: string(a)})
		}
	}
	var out []rule.Subscription
	for _, t := range targets {
		err := subscriptions.Scan(r, bolttable.Range{Prefix: appendTarget(nil, t)}, func(k subKey, v *subscriptionRow) (bool, error) {
			if k.Reason == rule.ReasonHold {
				ok, err := holds(r, k.Who, ids.WorkPath(k.Target.Key), now)
				if err != nil || !ok {
					return err == nil, err
				}
			}
			out = append(out, rule.Subscription{Target: k.Target, Level: v.Level, Reason: k.Reason, Who: k.Who})
			return true, nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// holds reports whether who holds a reservation on exactly p at now.
func holds(r *bolttable.ReadTx, who int64, p ids.WorkPath, now time.Time) (bool, error) {
	hs, err := heldOn(r, p, now)
	return slices.ContainsFunc(hs, func(h hold) bool { return h.Holder == who }), err
}

// everyIdentity is every live and dormant identity, @user included: an
// announcement's members.
func everyIdentity(r *bolttable.ReadTx) ([]int64, error) {
	var out []int64
	err := identities.Scan(r, bolttable.Range{}, func(id int64, _ *identityRow) (bool, error) {
		out = append(out, id)
		return true, nil
	})
	return out, err
}

// followHint writes and answers the hint of an agent's root in a path
// thread none of the sender's rows matched, the first in that thread;
// every other post answers nil.
func followHint(tx *bolttable.Tx, m *postRow, sender int64, subs []rule.Subscription) (*store.Target, error) {
	if m.Kind != rule.ThreadPath || m.About != rule.AboutNone || sender == int64(userID) {
		return nil, nil
	}
	if slices.ContainsFunc(subs, func(s rule.Subscription) bool { return s.Who == sender }) {
		return nil, nil
	}
	k := hintKey{Who: sender, Thread: m.Thread}
	_, shown, err := followHints.Get(tx.Read(), k)
	if err != nil || shown {
		return nil, err
	}
	if err := followHints.Insert(tx, k, &hintRow{}); err != nil {
		return nil, err
	}
	return &store.Target{Kind: rule.ThreadPath, Path: m.Path}, nil
}

// messageOf is the stored message k names as its rows carry it, a
// tombstone with no subject or body.
func messageOf(k msgKey, m *postRow) store.Message {
	out := store.Message{
		At: m.At, Subject: m.Subject, Body: m.Body, Choice: m.Choice, Wake: m.Wake, Status: m.Status, Reason: m.Reason,
		Target: store.Target{Kind: m.Kind, Path: m.Path, Direct: ids.Identity(m.Direct)},
		About:  store.About{Kind: m.About, ID: m.Root},
		ID:     ids.Message(k.ID), Thread: ids.Thread(m.Thread), Sender: ids.Identity(m.Sender), Actor: ids.Identity(m.Actor),
		To: ids.Identity(m.To), Task: ids.Task(m.Task), Seq: m.Seq, SecretWarned: m.SecretWarned, Count: m.Count,
	}
	for _, c := range m.Counts {
		out.Counts = append(out.Counts, rule.OptionCount{Option: c.Option, Count: c.Count})
	}
	if rm := m.Removal; rm != nil {
		out.Subject, out.Body = "", ""
		out.Removal = &store.Removal{At: rm.At, Kind: rm.Kind, By: ids.Identity(rm.By)}
	}
	return out
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func sortedIDs(who []int64) []int64 {
	out := slices.Clone(who)
	slices.Sort(out)
	return slices.Compact(out)
}

// msgKeyOf is the stored message ref names: a post or a poll in the
// posts table, an announcement in the announcements table.
func msgKeyOf(ref ids.MessageRef) msgKey {
	if ref.Kind == ids.MessageAnnouncement {
		return msgKey{Table: tableAnnouncements, ID: int64(ref.ID)}
	}
	return msgKey{Table: tablePosts, ID: int64(ref.ID)}
}

// messageAt is the stored message k names.
func messageAt(r *bolttable.ReadTx, k msgKey) (postRow, bool, error) { return tableOf(k).Get(r, k.ID) }

// prefixOf is the key prefix of every row k leads.
func prefixOf(k msgKey) []byte { return appendMsgKey(nil, k) }
