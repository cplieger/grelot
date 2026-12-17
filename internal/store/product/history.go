package product

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// History answers q's page newest first, in one read: the roots of
// q.Thread, or of every thread q.Reader reads when it is 0, or with
// q.About the comments on that root, tombstones in place. A direct thread
// is read only by its two parties and @user; a thread no row holds, or an
// about naming no root, answers an empty page.
func (s *Messages) History(ctx context.Context, q *store.HistoryQuery) (store.HistoryPage, error) {
	var out store.HistoryPage
	now := s.f.now()
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		var ms []store.Message
		var err error
		if q.About.Kind != "" && q.About.Kind != rule.AboutNone {
			ms, out.Root, err = aboutPage(r, q, now)
		} else {
			ms, err = rootPage(r, q, now)
		}
		if err != nil {
			return err
		}
		slices.SortFunc(ms, func(a, b store.Message) int { return cmp.Compare(b.Seq, a.Seq) })
		out.Page, err = paged(s.f, r, q.Window, now, ms, func(m *store.Message) []byte { return newestFirst(m.Seq) })
		return err
	})
	return out, err
}

func rootPage(r *bolttable.ReadTx, q *store.HistoryQuery, now time.Time) ([]store.Message, error) {
	var roots []store.Message
	err := threads.Scan(r, bolttable.Range{}, func(id int64, th *threadRow) (bool, error) {
		if (q.Thread != 0 && id != int64(q.Thread)) || !reads(th, int64(q.Reader)) {
			return true, nil
		}
		ms, err := rootsIn(r, id, int64(q.Reader), now)
		roots = append(roots, ms...)
		return err == nil, err
	})
	return roots, err
}

// aboutPage is the comments on q.About's root, a poll's ballots of
// q.Choice only when it is set, and the root as q.Reader reads it.
func aboutPage(r *bolttable.ReadTx, q *store.HistoryQuery, now time.Time) ([]store.Message, *store.HistoryRoot, error) {
	reader := int64(q.Reader)
	root, hr, err := aboutRoot(r, q.About, reader, now)
	if err != nil || hr == nil {
		return nil, nil, err
	}
	cs, err := comments(r, root.Kind, root.ID)
	if err != nil {
		return nil, nil, err
	}
	var out []store.Message
	for i := range cs {
		if q.Choice != "" && (cs[i].Status != "" || cs[i].Choice != q.Choice) {
			continue
		}
		m, err := render(r, reader, now, msgKey{Table: tablePosts, ID: cs[i].id}, &cs[i].postRow)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, m)
	}
	return out, hr, nil
}

// aboutRoot is the root a names as reader sees it and its history row: a
// task's id with its opening post when one exists. A ref naming no root,
// or one reader does not see, answers a nil row; a removed root reads as
// its tombstone with its comments, which stay as they were.
func aboutRoot(r *bolttable.ReadTx, a store.About, reader int64, now time.Time) (resolved, *store.HistoryRoot, error) {
	if a.Kind == rule.AboutTask {
		return taskHistoryRoot(r, a.ID, reader, now)
	}
	root, err := rootOf(r, a, reader, false, storedPost)
	if _, refused := errors.AsType[*store.RootError](err); refused {
		return resolved{}, nil, nil
	}
	if err != nil {
		return resolved{}, nil, err
	}
	m, err := render(r, reader, now, msgKey{Table: tablePosts, ID: root.ID}, &root.Row)
	return root, &store.HistoryRoot{Message: &m}, err
}

// newestFirst is the position of seq in a list sorted newest first.
func newestFirst(seq uint64) []byte { return ordkey.AppendUint64Desc(nil, seq) }

// reads reports whether reader reads th's history.
func reads(th *threadRow, reader int64) bool {
	return th.Kind != rule.ThreadDirect || reader == th.A || reader == th.B || reader == int64(userID)
}

// visible reports whether reader sees the message m stored under k: a
// path or announce message is seen by everyone; a direct one by the
// readers of its thread (reads), its sender, a posting delegate's parent
// and each identity it was delivered to, a parent's copy included. Every
// other reader is answered as for an id that names no message.
func visible(r *bolttable.ReadTx, k msgKey, m *postRow, reader int64) (bool, error) {
	if m.Kind != rule.ThreadDirect || reader == m.Sender || (m.Parent != 0 && reader == m.Parent) {
		return true, nil
	}
	th, found, err := threads.Get(r, m.Thread)
	switch {
	case err != nil:
		return false, err
	case found && reads(&th, reader):
		return true, nil
	}
	_, delivered, err := deliveries.Get(r, deliveryKey{msgKey: k, Who: reader})
	return delivered, err
}

// rootsIn is every root of thread as reader reads it at now, in seq
// order.
func rootsIn(r *bolttable.ReadTx, thread, reader int64, now time.Time) ([]store.Message, error) {
	var out []store.Message
	scan := func(ix *bolttable.Index[int64, postRow], table string) error {
		return ix.Scan(r, bolttable.Range{Prefix: ordkey.AppendInt64(nil, thread)}, func(hit bolttable.IndexHit[int64]) (bool, error) {
			m, found, err := ix.Row(r, hit)
			if err != nil || !found {
				return err == nil, err
			}
			if m.About != rule.AboutNone {
				return true, nil
			}
			msg, err := render(r, reader, now, msgKey{Table: table, ID: hit.RowKey}, &m)
			out = append(out, msg)
			return err == nil, err
		})
	}
	if err := scan(postsByThread, tablePosts); err != nil {
		return nil, err
	}
	if err := scan(announcedByThread, tableAnnouncements); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b store.Message) int { return cmp.Compare(a.Seq, b.Seq) })
	return out, nil
}

// Conversations answers the threads who reads among those it was
// delivered to, posted in or follows, each with its newest root and who's
// unread deliveries in it, newest first, in one read.
func (s *Messages) Conversations(ctx context.Context, who ids.Identity, w store.Window) (store.Page[store.Conversation], error) {
	var out store.Page[store.Conversation]
	now := s.f.now()
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		unread, err := threadsOf(r, int64(who))
		if err != nil {
			return err
		}
		var cs []store.Conversation
		for thread, n := range unread {
			c, found, cerr := conversationOf(r, thread, int64(who), now)
			if cerr != nil {
				return cerr
			}
			if found {
				c.Unread = n
				cs = append(cs, c)
			}
		}
		slices.SortFunc(cs, func(a, b store.Conversation) int { return cmp.Compare(b.Last.Seq, a.Last.Seq) })
		out, err = paged(s.f, r, w, now, cs, func(c *store.Conversation) []byte { return newestFirst(c.Last.Seq) })
		return err
	})
	return out, err
}

// conversationOf is thread as who sees it at now, its newest root last;
// found is false for a thread with no root, and for a direct thread who
// does not read, such as one a parent holds a delegate's copies of. A
// direct thread names its other side; for @user, which reads a thread it
// is no side of, it names the newest root's addressee.
func conversationOf(r *bolttable.ReadTx, thread, who int64, now time.Time) (c store.Conversation, found bool, err error) {
	th, found, err := threads.Get(r, thread)
	if err != nil || !found {
		return c, false, err
	}
	if !reads(&th, who) {
		return c, false, nil
	}
	roots, err := rootsIn(r, thread, who, now)
	if err != nil || len(roots) == 0 {
		return c, false, err
	}
	c = store.Conversation{Target: store.Target{Kind: th.Kind, Path: th.Path}, Last: roots[len(roots)-1], Thread: ids.Thread(thread)}
	if th.Kind == rule.ThreadDirect {
		switch who {
		case th.A:
			c.Target.Direct = ids.Identity(th.B)
		case th.B:
			c.Target.Direct = ids.Identity(th.A)
		default:
			c.Target.Direct = c.Last.Target.Direct
		}
	}
	return c, true, nil
}

// threadsOf is every thread who has a delivery in, posted in or follows,
// with its unread deliveries there.
func threadsOf(r *bolttable.ReadTx, who int64) (map[int64]int, error) {
	out := map[int64]int{}
	err := deliveriesByReader.Scan(r, bolttable.Range{Prefix: ordkey.AppendInt64(nil, who)}, func(hit bolttable.IndexHit[deliveryKey]) (bool, error) {
		d, found, err := deliveriesByReader.Row(r, hit)
		if err != nil || !found {
			return err == nil, err
		}
		n := out[d.Thread]
		if d.Read.IsZero() {
			n++
		}
		out[d.Thread] = n
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	sent := func(_ int64, m *postRow) (bool, error) {
		if _, listed := out[m.Thread]; m.Sender == who && !listed {
			out[m.Thread] = 0
		}
		return true, nil
	}
	if serr := posts.Scan(r, bolttable.Range{}, sent); serr != nil {
		return nil, serr
	}
	if serr := announcements.Scan(r, bolttable.Range{}, sent); serr != nil {
		return nil, serr
	}
	return out, followedThreads(r, who, out)
}

func followedThreads(r *bolttable.ReadTx, who int64, out map[int64]int) error {
	var perr error
	err := subscriptionRows(r, who, func(k subKey) {
		if k.Target.Kind != rule.TargetThread || k.Reason != rule.ReasonFollow || perr != nil {
			return
		}
		id, err := strconv.ParseInt(k.Target.Key, 10, 64)
		if err != nil {
			perr = fmt.Errorf("product: a thread follow keyed %q: %w", k.Target.Key, err)
			return
		}
		if _, listed := out[id]; !listed {
			out[id] = 0
		}
	})
	return cmp.Or(err, perr)
}

// Receipts answers every delivery of the message ref names, a parent's
// copy included, by recipient id, as reader reads them;
// store.ErrNotFound when it names none reader sees.
func (s *Messages) Receipts(ctx context.Context, ref ids.MessageRef, reader ids.Identity) ([]store.Receipt, error) {
	var out []store.Receipt
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		k := msgKeyOf(ref)
		m, found, err := messageAt(r, k)
		if err != nil {
			return err
		}
		if found {
			found, err = visible(r, k, &m, int64(reader))
		}
		switch {
		case err != nil:
			return err
		case !found:
			return store.ErrNotFound
		}
		return deliveries.Scan(r, bolttable.Range{Prefix: prefixOf(k)}, func(dk deliveryKey, d *deliveryRow) (bool, error) {
			out = append(out, store.Receipt{Who: ids.Identity(dk.Who), Read: d.Read, Woken: d.Woken})
			return true, nil
		})
	})
	return out, err
}

// taskHistoryRoot is the task id as an about read's root, with its
// opening post while that lives; a nil row for no task.
func taskHistoryRoot(r *bolttable.ReadTx, id, reader int64, now time.Time) (resolved, *store.HistoryRoot, error) {
	root, err := taskRoot(r, id)
	if _, refused := errors.AsType[*store.RootError](err); refused {
		return resolved{}, nil, nil
	}
	if err != nil {
		return resolved{}, nil, err
	}
	hr := &store.HistoryRoot{Task: ids.Task(id)}
	hit, found, err := postsByOpens.Lookup(r, ordkey.AppendInt64(nil, id))
	if err != nil || !found {
		return root, hr, err
	}
	m, found, err := postsByOpens.Row(r, hit)
	if err != nil || !found {
		return root, hr, err
	}
	opened, err := render(r, reader, now, msgKey{Table: tablePosts, ID: hit.RowKey}, &m)
	hr.Opened = &opened
	return root, hr, err
}
