package product

import (
	"context"
	"slices"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// Replace overwrites the subject, body and a ballot's choice of rp.Ref's
// message in one write, keeping its id, place, deliveries and comments;
// each read delivery becomes unread again. It refuses, in order:
// store.ErrNotFound (a message rp.By does not see too), ErrReplaceRemoved,
// ErrNotSender (anyone but the sender or a posting delegate's parent),
// ErrReplacePoll, ErrRetractClosed, ErrChoiceNotBallot, then a ballot's
// poll refusals as a *store.RootError. A repeat writes nothing and answers
// Changed false; the answer's names are read in the same write.
func (s *Messages) Replace(ctx context.Context, rp *store.Replace) (store.Replaced, error) {
	var out store.Replaced
	err := s.f.update(ctx, func(tx *bolttable.Tx) error {
		var err error
		if out, err = replaceIn(tx, rp); err != nil {
			return err
		}
		out.Names, err = namedOf(tx.Read(), out.Message.Identities(), nowOf(tx))
		return err
	})
	return out, err
}

func replaceIn(tx *bolttable.Tx, rp *store.Replace) (store.Replaced, error) {
	r, now := tx.Read(), nowOf(tx)
	k := msgKeyOf(rp.Ref)
	m, found, err := messageAt(r, k)
	if err == nil && found {
		found, err = visible(r, k, &m, int64(rp.By))
	}
	if err != nil {
		return store.Replaced{}, err
	}
	if !found {
		return store.Replaced{}, store.ErrNotFound
	}
	choice, err := replaceable(r, &m, rp, now)
	if err != nil {
		return store.Replaced{}, err
	}
	out := store.Replaced{RetractBy: m.At.Add(store.RetractWindow)}
	if m.Subject != rp.Subject || m.Body != rp.Body || m.Choice != choice {
		out.Changed = true
		// The commit stamp orders the replace, the clock dates it: an
		// inbox read that took its snapshot before this commit has a
		// lower StampHead, so its ack leaves the replacement unread,
		// while readers see the time it was made.
		stamp, serr := tx.Stamp()
		if serr != nil {
			return store.Replaced{}, serr
		}
		m.Subject, m.Body, m.Choice, m.SecretWarned = rp.Subject, rp.Body, choice, rp.SecretWarned
		m.ReplacedAt, m.ReplacedStamp = now, stamp
		if out.Rearmed, err = rearm(tx, k, now); err != nil {
			return store.Replaced{}, err
		}
		if uerr := tableOf(k).UpdateExisting(tx, k.ID, &m); uerr != nil {
			return store.Replaced{}, uerr
		}
		if merr := markThread(tx, m.Thread, m.Path); merr != nil {
			return store.Replaced{}, merr
		}
	}
	out.Message, err = render(tx.Read(), int64(rp.By), now, k, &m)
	return out, err
}

// replaceable checks rp against the stored m at now and answers the
// choice the replacement keeps.
func replaceable(r *bolttable.ReadTx, m *postRow, rp *store.Replace, now time.Time) (string, error) {
	by := int64(rp.By)
	switch {
	case m.Removal != nil:
		return "", store.ErrReplaceRemoved
	case m.Sender == 0 || (by != m.Sender && (m.Parent == 0 || by != m.Parent)):
		return "", store.ErrNotSender
	case m.Poll != nil:
		return "", store.ErrReplacePoll
	case !now.Before(m.At.Add(store.RetractWindow)):
		return "", store.ErrRetractClosed
	}
	if m.About != rule.AboutPoll {
		if rp.Choice != nil {
			return "", store.ErrChoiceNotBallot
		}
		return m.Choice, nil
	}
	return ballotChoice(r, m, rp.Choice, now)
}

// ballotReplaceBy is the instant until which the ballot b on poll can be
// replaced: the earlier of its retract window's end and the poll's close,
// and the zero instant once either is removed. A ballot's render answers
// it as its replace_by and its replace is refused from it on, so the two
// never disagree.
func ballotReplaceBy(b, poll *postRow) time.Time {
	if b.Removal != nil || poll.Poll == nil || poll.Removal != nil {
		return time.Time{}
	}
	return minTime(b.At.Add(store.RetractWindow), poll.Poll.ClosesAt)
}

// ballotChoice is the choice a replace of the ballot m keeps: choice when
// set, else its own. Past ballotReplaceBy it is refused root_unknown when
// its poll is removed and poll_closed when it has closed; replaceable has
// refused a removed ballot and a closed window before.
func ballotChoice(r *bolttable.ReadTx, m *postRow, choice *string, now time.Time) (string, error) {
	poll, _, err := posts.Get(r, m.Root)
	if err != nil {
		return "", err
	}
	if !now.Before(ballotReplaceBy(m, &poll)) {
		if poll.Poll == nil || poll.Removal != nil {
			return "", rootErr(store.ErrRootUnknown)
		}
		return "", &store.RootError{Err: store.ErrPollClosed, ClosesAt: poll.Poll.ClosesAt}
	}
	if choice == nil {
		return m.Choice, nil
	}
	if !slices.Contains(poll.Poll.Options, *choice) {
		return "", &store.RootError{Err: store.ErrPollChoiceUnknown, Options: slices.Clone(poll.Poll.Options)}
	}
	return *choice, nil
}

// rearm makes each read delivery of k unread again, stamped at now, and
// answers how many it re-armed.
func rearm(tx *bolttable.Tx, k msgKey, now time.Time) (int, error) {
	type hit struct {
		k deliveryKey
		d deliveryRow
	}
	var again []hit
	err := deliveries.Scan(tx.Read(), bolttable.Range{Prefix: prefixOf(k)}, func(dk deliveryKey, d *deliveryRow) (bool, error) {
		if re, _ := rule.Rearm(!d.Read.IsZero(), d.Woken); re {
			d.Read, d.ReplacedAt = time.Time{}, now
			again = append(again, hit{k: dk, d: *d})
		}
		return true, nil
	})
	if err != nil {
		return 0, err
	}
	for i := range again {
		if err := deliveries.UpdateExisting(tx, again[i].k, &again[i].d); err != nil {
			return 0, err
		}
	}
	return len(again), nil
}

// tableOf is the table k's message is stored in.
func tableOf(k msgKey) *bolttable.Table[int64, postRow] {
	if k.Table == tableAnnouncements {
		return announcements
	}
	return posts
}

// TaskPolls answers every standing poll linked to task, newest first, in
// one read; a task no poll links answers none.
func (s *Messages) TaskPolls(ctx context.Context, task ids.Task) ([]store.PollLink, error) {
	var out []store.PollLink
	now := s.f.now()
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		return pollsByTask.Scan(r, bolttable.Range{Prefix: ordkey.AppendInt64(nil, int64(task))}, func(hit bolttable.IndexHit[int64]) (bool, error) {
			m, found, err := pollsByTask.Row(r, hit)
			if err != nil || !found {
				return err == nil, err
			}
			out = append(out, store.PollLink{
				ClosesAt: m.Poll.ClosesAt, Question: m.Subject, Closed: !now.Before(m.Poll.ClosesAt),
				Ref: ids.MessageRef{Kind: ids.MessagePoll, ID: ids.Message(hit.RowKey)},
			})
			return true, nil
		})
	})
	slices.Reverse(out)
	return out, err
}
