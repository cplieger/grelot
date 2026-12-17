package product

import (
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// render is the message k names as reader reads it at now: a comment
// with its root's subject, a root with its live comment count and
// whether reader follows or wrote it, a poll with its tally and reader's
// ballot, and ReplacedAt as replacedFor sets it.
func render(r *bolttable.ReadTx, reader int64, now time.Time, k msgKey, m *postRow) (store.Message, error) {
	out := messageOf(k, m)
	if err := replacedFor(r, reader, k, m, &out); err != nil {
		return out, err
	}
	switch {
	case m.About != rule.AboutNone:
		return out, aboutOf(r, m, &out.About)
	case k.Table != tablePosts:
		out.Following = reader == m.Sender
		return out, nil
	}
	kind := rule.AboutPost
	if m.Poll != nil {
		kind = rule.AboutPoll
	}
	var err error
	if out.Comments, err = commentCount(r, kind, k.ID); err != nil {
		return out, err
	}
	if out.Following, err = follows(r, reader, kind, k.ID); err != nil {
		return out, err
	}
	out.Following = out.Following || reader == m.Sender
	if out.Opens, err = opensOf(r, reader, m.Opens); err != nil {
		return out, err
	}
	if m.Poll != nil {
		out.Poll, err = pollOf(r, reader, now, k.ID, m)
	}
	return out, err
}

// replacedFor sets out.ReplacedAt as reader reads it: the post's own for
// its sender or the posting delegate's parent, else the time a replace
// re-armed reader's delivery, or a stale ack left it unread.
func replacedFor(r *bolttable.ReadTx, reader int64, k msgKey, m *postRow, out *store.Message) error {
	if reader == m.Sender || (m.Parent != 0 && reader == m.Parent) {
		out.ReplacedAt = m.ReplacedAt
		return nil
	}
	d, _, err := deliveries.Get(r, deliveryKey{msgKey: k, Who: reader})
	out.ReplacedAt = d.ReplacedAt
	return err
}

// aboutOf sets a comment's root subject, and Removed when that root is a
// tombstone.
func aboutOf(r *bolttable.ReadTx, m *postRow, a *store.About) error {
	if m.About == rule.AboutTask {
		t, found, err := tasks.Get(r, m.Root)
		if found {
			a.Subject = t.Title
		}
		return err
	}
	root, found, err := posts.Get(r, m.Root)
	if err != nil || !found {
		return err
	}
	if root.Removal != nil {
		a.Removed = true
		return nil
	}
	a.Subject = root.Subject
	return nil
}

func pollOf(r *bolttable.ReadTx, reader int64, now time.Time, id int64, m *postRow) (*store.Poll, error) {
	p := m.Poll
	counts, err := tally(r, id, p.Options)
	if err != nil {
		return nil, err
	}
	out := &store.Poll{ClosesAt: p.ClosesAt, Options: counts, BallotCount: p.BallotCount, Task: ids.Task(p.Task), Closed: !now.Before(p.ClosesAt)}
	if out.Closed {
		res := rule.Result(counts)
		out.Result = &res
	}
	hit, found, err := ballotsByVoter.Lookup(r, ballotKey(id, reader))
	if err != nil || !found {
		return out, err
	}
	b, found, err := ballotsByVoter.Row(r, hit)
	if err != nil || !found {
		return out, err
	}
	out.Mine = &store.MyBallot{Choice: b.Choice, Ref: ids.MessageRef{Kind: ids.MessagePost, ID: ids.Message(hit.RowKey)}}
	if by := ballotReplaceBy(&b, m); now.Before(by) {
		out.Mine.ReplaceBy = by
	}
	return out, nil
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// opensOf is each task an opening post opens as reader reads it now.
func opensOf(r *bolttable.ReadTx, reader int64, opens []int64) ([]store.Opened, error) {
	var out []store.Opened
	for _, id := range opens {
		t, found, err := tasks.Get(r, id)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		o := store.Opened{Title: t.Title, ID: ids.Task(id), Ready: t.ready()}
		if o.Comments, err = commentCount(r, rule.AboutTask, id); err != nil {
			return nil, err
		}
		if o.Following, err = follows(r, reader, rule.AboutTask, id); err != nil {
			return nil, err
		}
		o.Following = o.Following || reader == t.Owner || (t.Owner == 0 && reader == t.Creator)
		out = append(out, o)
	}
	return out, nil
}
