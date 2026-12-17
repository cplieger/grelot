package product

import (
	"context"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// unreadDelivery is one of a reader's unread deliveries, with its message.
type unreadDelivery struct {
	key deliveryKey
	d   deliveryRow
	m   postRow
}

// unreadOf is who's unread deliveries in seq order, each with its message.
func unreadOf(r *bolttable.ReadTx, who int64) ([]unreadDelivery, error) {
	var out []unreadDelivery
	err := deliveriesByReader.Scan(r, bolttable.Range{Prefix: ordkey.AppendInt64(nil, who)}, func(hit bolttable.IndexHit[deliveryKey]) (bool, error) {
		d, found, err := deliveriesByReader.Row(r, hit)
		if err != nil || !found || !d.Read.IsZero() {
			return err == nil, err
		}
		m, found, err := messageAt(r, hit.RowKey.msgKey)
		if err != nil || !found {
			return err == nil, err
		}
		out = append(out, unreadDelivery{key: hit.RowKey, d: d, m: m})
		return true, nil
	})
	return out, err
}

// countUnread is who's unread deliveries, split by whether they woke it.
func countUnread(r *bolttable.ReadTx, who int64) (store.Unread, error) {
	us, err := unreadOf(r, who)
	return unreadCounts(us), err
}

func unreadCounts(us []unreadDelivery) store.Unread {
	var out store.Unread
	for i := range us {
		if us[i].d.Woken {
			out.Wake++
		} else {
			out.Quiet++
		}
	}
	return out
}

// lastRead is who's newest ack's time, zero before its first.
func lastRead(r *bolttable.ReadTx, who int64) (time.Time, error) {
	row, _, err := acks.Get(r, who)
	return row.At, err
}

// Inbox answers w's page of who's unread deliveries in seq order and
// every removal notice who holds, with the read's commit stamp head, in
// one read that writes nothing.
func (s *Messages) Inbox(ctx context.Context, who ids.Identity, w store.Window) (store.InboxPage, error) {
	var out store.InboxPage
	now := s.f.now()
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		var err error
		if out.Head, _, err = r.StampHead(); err != nil {
			return err
		}
		us, err := unreadOf(r, int64(who))
		if err != nil {
			return err
		}
		ms := make([]store.Message, len(us))
		for i := range us {
			if ms[i], err = render(r, int64(who), now, us[i].key.msgKey, &us[i].m); err != nil {
				return err
			}
		}
		if out.Page, err = paged(s.f, r, w, now, ms, func(m *store.Message) []byte { return ordkey.AppendUint64(nil, m.Seq) }); err != nil {
			return err
		}
		if out.Notices, err = noticesOf(r, int64(who)); err != nil {
			return err
		}
		out.Names, err = namedOf(r, inboxNames(&out), now)
		return err
	})
	return out, err
}

// inboxNames is every identity that the rows and the notices of in name.
func inboxNames(in *store.InboxPage) []ids.Identity {
	var who []ids.Identity
	for i := range in.Page.Rows {
		m := &in.Page.Rows[i]
		who = append(who, m.Sender, m.Actor, m.To, m.Target.Direct)
		if m.Removal != nil {
			who = append(who, m.Removal.By)
		}
	}
	for i := range in.Notices {
		who = append(who, in.Notices[i].By)
	}
	return who
}

// noticesOf is who's removal notices in id order.
func noticesOf(r *bolttable.ReadTx, who int64) ([]store.Notice, error) {
	var out []store.Notice
	err := removalNotices.Scan(r, bolttable.Range{Prefix: ordkey.AppendInt64(nil, who)}, func(k noticeKey, n *noticeRow) (bool, error) {
		out = append(out, noticeOf(k, n))
		return true, nil
	})
	return out, err
}

func noticeOf(k noticeKey, n *noticeRow) store.Notice {
	out := store.Notice{At: n.At, Kind: n.Kind, ID: ids.Notice(k.ID), Thread: ids.Thread(n.Thread), By: ids.Identity(n.By)}
	switch n.Table {
	case tableAnnouncements:
		out.Ref = ids.MessageRef{Kind: ids.MessageAnnouncement, ID: ids.Message(n.Message)}
	case tablePosts:
		kind := ids.MessagePost
		if n.Poll {
			kind = ids.MessagePoll
		}
		out.Ref = ids.MessageRef{Kind: kind, ID: ids.Message(n.Message)}
	}
	return out
}

// Ack applies one inbox page's ack to who in one write: each unread
// delivery from seq a.Lo to a.Hi is marked read, unless a commit stamped
// after a.Head replaced its message, which leaves it unread and stamped
// with that replace (rule.AckMarks); who's notices up to a.NoticeThrough
// are deleted, and the ack is recorded as who's last read at a.At.
func (s *Messages) Ack(ctx context.Context, who ids.Identity, a store.Ack) error {
	return s.f.update(ctx, func(tx *bolttable.Tx) error {
		if a.Hi != 0 {
			if err := ackRange(tx, int64(who), a); err != nil {
				return err
			}
		}
		if a.NoticeThrough != 0 {
			through := appendNoticeKey(nil, noticeKey{Who: int64(who), ID: int64(a.NoticeThrough) + 1})
			if err := dropNotices(tx, &bolttable.Range{Prefix: ordkey.AppendInt64(nil, int64(who)), To: through}); err != nil {
				return err
			}
		}
		return acks.Put(tx, int64(who), &ackRow{At: a.At, Head: a.Head, Lo: a.Lo, Hi: a.Hi, Notices: int64(a.NoticeThrough)})
	})
}

func ackRange(tx *bolttable.Tx, who int64, a store.Ack) error {
	r := tx.Read()
	rg := bolttable.Range{From: readerKey(who, a.Lo), To: readerKey(who, a.Hi+1)}
	type acked struct {
		k deliveryKey
		d deliveryRow
	}
	var done []acked
	err := deliveriesByReader.Scan(r, rg, func(hit bolttable.IndexHit[deliveryKey]) (bool, error) {
		d, found, err := deliveriesByReader.Row(r, hit)
		if err != nil || !found || !d.Read.IsZero() {
			return err == nil, err
		}
		m, found, err := messageAt(r, hit.RowKey.msgKey)
		if err != nil || !found {
			return err == nil, err
		}
		if rule.AckMarks(m.ReplacedStamp, a.Head) {
			d.Read = a.At
		} else {
			d.ReplacedAt = m.ReplacedAt
		}
		done = append(done, acked{k: hit.RowKey, d: d})
		return true, nil
	})
	if err != nil {
		return err
	}
	for i := range done {
		if err := deliveries.UpdateExisting(tx, done[i].k, &done[i].d); err != nil {
			return err
		}
	}
	return nil
}

// dropNotices deletes the notices rg selects.
func dropNotices(tx *bolttable.Tx, rg *bolttable.Range) error {
	var ks []noticeKey
	err := removalNotices.Scan(tx.Read(), *rg, func(k noticeKey, _ *noticeRow) (bool, error) {
		ks = append(ks, k)
		return true, nil
	})
	if err != nil {
		return err
	}
	for _, k := range ks {
		if _, err := removalNotices.Delete(tx, k); err != nil {
			return err
		}
	}
	return nil
}

// Unread counts who's unread deliveries in one read: those that woke it
// and the quiet ones, a parent's copies among them.
func (s *Messages) Unread(ctx context.Context, who ids.Identity) (store.Unread, error) {
	var out store.Unread
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		var err error
		out, err = countUnread(r, int64(who))
		return err
	})
	return out, err
}

// Hold answers the stop hook's hold for the live identity id in one read
// that writes nothing: its unread counts, the newest unread delivery, and
// Block while one of them woke it. last changes nothing a hold reads: the
// hook alone decides whether the turn stays open.
func (s *Hooks) Hold(ctx context.Context, id ids.Identity, _ bool) (store.Held, error) {
	out := store.Held{Wake: wakePullOnly}
	now := s.f.now()
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		row, found, err := identityAt(r, int64(id))
		switch {
		case err != nil:
			return err
		case !found || !row.live(now):
			return store.ErrNotFound
		}
		us, err := unreadOf(r, int64(id))
		if err != nil {
			return err
		}
		out.Unread = unreadCounts(us)
		if n := len(us); n > 0 {
			out.Shown = new(refOf(us[n-1].key.msgKey, &us[n-1].m))
		}
		out.Block = out.Unread.Wake > 0
		return nil
	})
	return out, err
}

// refOf is the typed reference of the message m stored under k.
func refOf(k msgKey, m *postRow) ids.MessageRef {
	switch {
	case k.Table == tableAnnouncements:
		return ids.MessageRef{Kind: ids.MessageAnnouncement, ID: ids.Message(k.ID)}
	case m.Poll != nil:
		return ids.MessageRef{Kind: ids.MessagePoll, ID: ids.Message(k.ID)}
	}
	return ids.MessageRef{Kind: ids.MessagePost, ID: ids.Message(k.ID)}
}
