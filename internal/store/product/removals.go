package product

import (
	"context"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// Remove tombstones rm.Ref's message in one write: its subject and body
// are cleared, each reader whose delivery was read and its receipt
// watch's sender get one notice, the watch and a root's post follows end.
// A message rm.By does not see is store.ErrNotFound, as a missing one is.
// A retract is refused store.ErrNotSender for anyone but the sender or a
// posting delegate's parent, then store.ErrRetractClosed once the hour
// from its posting has passed; a tombstone answers itself, First false,
// and writes nothing. The answer's names are read in the same write.
func (s *Messages) Remove(ctx context.Context, rm store.Remove) (store.Removed, error) {
	var out store.Removed
	err := s.f.update(ctx, func(tx *bolttable.Tx) error {
		var err error
		if out.Message, out.First, err = removeIn(tx, rm); err != nil {
			return err
		}
		out.Names, err = namedOf(tx.Read(), out.Message.Identities(), nowOf(tx))
		return err
	})
	return out, err
}

func removeIn(tx *bolttable.Tx, rm store.Remove) (store.Message, bool, error) {
	r, now, by := tx.Read(), nowOf(tx), int64(rm.By)
	k := msgKeyOf(rm.Ref)
	m, found, err := messageAt(r, k)
	if err == nil && found {
		found, err = visible(r, k, &m, by)
	}
	switch {
	case err != nil:
		return store.Message{}, false, err
	case !found:
		return store.Message{}, false, store.ErrNotFound
	}
	retract := rm.Kind == store.RemovalRetracted
	switch {
	case retract && (m.Sender == 0 || (by != m.Sender && (m.Parent == 0 || by != m.Parent))):
		return store.Message{}, false, store.ErrNotSender
	case m.Removal != nil:
		out, rerr := render(r, by, now, k, &m)
		return out, false, rerr
	case retract && !now.Before(m.At.Add(store.RetractWindow)):
		return store.Message{}, false, store.ErrRetractClosed
	}
	if terr := tombstone(tx, k, &m, rm.Kind, by); terr != nil {
		return store.Message{}, false, terr
	}
	out, err := render(tx.Read(), by, now, k, &m)
	return out, true, err
}

// tombstone makes m, stored under k, the tombstone of kind's removal by
// by, noticing its readers and ending what follows it.
func tombstone(tx *bolttable.Tx, k msgKey, m *postRow, kind store.RemovalKind, by int64) error {
	now := nowOf(tx)
	who, err := dropMessage(tx, k, m, false)
	if err != nil {
		return err
	}
	if err := notify(tx, who, &noticeRow{At: now, Kind: kind, Table: k.Table, Message: k.ID, Poll: m.Poll != nil, Thread: m.Thread, By: by}); err != nil {
		return err
	}
	m.Subject, m.Body = "", ""
	m.Removal = &removalRow{At: now, Kind: kind, By: by}
	if err := tableOf(k).UpdateExisting(tx, k.ID, m); err != nil {
		return err
	}
	return markThread(tx, m.Thread, m.Path)
}

// dropMessage ends k's receipt watch and, on a root, its post follows,
// and with deliveriesToo deletes its deliveries too. It answers who a
// removal notices: each recipient whose delivery was read and the
// watch's sender.
func dropMessage(tx *bolttable.Tx, k msgKey, m *postRow, deliveriesToo bool) ([]int64, error) {
	who, keys, err := readersOf(tx.Read(), k)
	if err != nil {
		return nil, err
	}
	w, watched, err := receiptWatches.Get(tx.Read(), k)
	if err != nil {
		return nil, err
	}
	if watched {
		who = append(who, w.Sender)
		if _, err := receiptWatches.Delete(tx, k); err != nil {
			return nil, err
		}
	}
	if k.Table == tablePosts && m.About == rule.AboutNone {
		if err := dropTarget(tx, rule.Target{Kind: rule.TargetPost, Key: itoa(k.ID)}); err != nil {
			return nil, err
		}
	}
	if !deliveriesToo {
		return who, nil
	}
	for _, dk := range keys {
		if _, err := deliveries.Delete(tx, dk); err != nil {
			return nil, err
		}
	}
	return who, nil
}

// readersOf is each recipient whose delivery of k was read, and every
// delivery's key.
func readersOf(r *bolttable.ReadTx, k msgKey) (who []int64, keys []deliveryKey, err error) {
	err = deliveries.Scan(r, bolttable.Range{Prefix: prefixOf(k)}, func(dk deliveryKey, d *deliveryRow) (bool, error) {
		if !d.Read.IsZero() {
			who = append(who, dk.Who)
		}
		keys = append(keys, dk)
		return true, nil
	})
	return who, keys, err
}

// dropTarget deletes every subscription row on t.
func dropTarget(tx *bolttable.Tx, t rule.Target) error {
	var ks []subKey
	err := subscriptions.Scan(tx.Read(), bolttable.Range{Prefix: appendTarget(nil, t)}, func(k subKey, _ *subscriptionRow) (bool, error) {
		ks = append(ks, k)
		return true, nil
	})
	if err != nil {
		return err
	}
	for _, k := range ks {
		if _, err := subscriptions.Delete(tx, k); err != nil {
			return err
		}
	}
	return nil
}

// notify writes n once to each identity in who, each under its own id
// from the notices' sequence.
func notify(tx *bolttable.Tx, who []int64, n *noticeRow) error {
	for _, id := range sortedIDs(who) {
		nid, err := nextID(tx, removalNotices, "grelot.removal_notices")
		if err != nil {
			return err
		}
		if err := removalNotices.Insert(tx, noticeKey{Who: id, ID: nid}, n); err != nil {
			return err
		}
	}
	return nil
}

// DeleteThread removes thread d.ID with its messages, their deliveries,
// receipt watches and post follows, the follows of the thread and its
// follow hints, in one write, giving each identity that had read one of
// its messages or watched one one notice naming the thread. A thread no
// row holds is store.ErrNotFound.
func (s *Messages) DeleteThread(ctx context.Context, d store.ThreadDelete) error {
	return s.f.update(ctx, func(tx *bolttable.Tx) error {
		id := int64(d.ID)
		th, found, err := threads.Get(tx.Read(), id)
		switch {
		case err != nil:
			return err
		case !found:
			return store.ErrNotFound
		}
		who, err := dropThreadMessages(tx, id)
		if err != nil {
			return err
		}
		if err := dropTarget(tx, rule.Target{Kind: rule.TargetThread, Key: itoa(id)}); err != nil {
			return err
		}
		if err := dropHints(tx, id); err != nil {
			return err
		}
		if _, err := threads.Delete(tx, id); err != nil {
			return err
		}
		n := noticeRow{At: nowOf(tx), Kind: store.RemovalDeleted, Thread: id, By: int64(d.By)}
		if err := notify(tx, who, &n); err != nil {
			return err
		}
		return markThread(tx, id, th.Path)
	})
}

// dropThreadMessages deletes every message of thread with its rows and
// answers who the thread's notice goes to.
func dropThreadMessages(tx *bolttable.Tx, thread int64) ([]int64, error) {
	var who []int64
	for _, tb := range []struct {
		ix    *bolttable.Index[int64, postRow]
		table string
	}{{postsByThread, tablePosts}, {announcedByThread, tableAnnouncements}} {
		ks, err := threadKeys(tx.Read(), tb.ix, tb.table, thread)
		if err != nil {
			return nil, err
		}
		for _, k := range ks {
			m, found, err := messageAt(tx.Read(), k)
			if err != nil || !found {
				return nil, err
			}
			noticed, err := dropMessage(tx, k, &m, true)
			if err != nil {
				return nil, err
			}
			who = append(who, noticed...)
			if _, err := tableOf(k).Delete(tx, k.ID); err != nil {
				return nil, err
			}
		}
	}
	return who, nil
}

// threadKeys is the key of every message of thread that ix, a by-thread
// index of table, holds, each hit confirmed by its row.
func threadKeys(r *bolttable.ReadTx, ix *bolttable.Index[int64, postRow], table string, thread int64) ([]msgKey, error) {
	var ks []msgKey
	err := ix.Scan(r, bolttable.Range{Prefix: ordkey.AppendInt64(nil, thread)}, func(hit bolttable.IndexHit[int64]) (bool, error) {
		_, found, err := ix.Row(r, hit)
		if found {
			ks = append(ks, msgKey{Table: table, ID: hit.RowKey})
		}
		return err == nil, err
	})
	return ks, err
}

// dropHints deletes every follow hint shown in thread.
func dropHints(tx *bolttable.Tx, thread int64) error {
	var ks []hintKey
	err := followHints.Scan(tx.Read(), bolttable.Range{}, func(k hintKey, _ *hintRow) (bool, error) {
		if k.Thread == thread {
			ks = append(ks, k)
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	for _, k := range ks {
		if _, err := followHints.Delete(tx, k); err != nil {
			return err
		}
	}
	return nil
}
