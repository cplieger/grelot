package product

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// resolved is a root a comment, a follow or a poll's task link names:
// its kind and id, and for a post or a poll its row.
type resolved struct {
	Kind rule.AboutKind
	Row  postRow
	ID   int64
}

// resolveRoot resolves a, as reader names it, to its root inside the
// caller's transaction: a comment named by its id resolves to its own
// root, and the root decides the answer, never the row a names; a post
// reader does not see is root_unknown, as a missing one is.
// postTakesPoll lets a post ref name a poll, as a follow does. Every
// refusal is a *store.RootError.
func resolveRoot(r *bolttable.ReadTx, a store.About, reader int64, postTakesPoll bool) (resolved, error) {
	return rootOf(r, a, reader, postTakesPoll, livePost)
}

// rootOf resolves a as resolveRoot does, reading each post with get.
func rootOf(r *bolttable.ReadTx, a store.About, reader int64, postTakesPoll bool, get func(*bolttable.ReadTx, int64) (postRow, error)) (resolved, error) {
	switch a.Kind {
	case rule.AboutTask:
		return taskRoot(r, a.ID)
	case rule.AboutPost, rule.AboutPoll:
	case rule.AboutNone:
		return resolved{}, fmt.Errorf("product: no root to resolve for about %s", a.Kind)
	}
	id := a.ID
	m, err := get(r, id)
	if err != nil {
		return resolved{}, err
	}
	seen, err := visible(r, msgKey{Table: tablePosts, ID: id}, &m, reader)
	switch {
	case err != nil:
		return resolved{}, err
	case !seen:
		return resolved{}, rootErr(store.ErrRootUnknown)
	}
	if m.About != rule.AboutNone {
		if m.About == rule.AboutTask {
			return resolved{}, mismatch(rule.AboutTask, m.Root)
		}
		id = m.Root
		if m, err = get(r, id); err != nil {
			return resolved{}, err
		}
	}
	return classify(&m, id, a.Kind, postTakesPoll)
}

// taskRoot is the task id as a root: in its home path's thread, its
// author its owner, else its creator.
func taskRoot(r *bolttable.ReadTx, id int64) (resolved, error) {
	t, found, err := tasks.Get(r, id)
	switch {
	case err != nil:
		return resolved{}, err
	case !found:
		return resolved{}, rootErr(store.ErrRootUnknown)
	}
	author := t.Owner
	if author == 0 {
		author = t.Creator
	}
	return resolved{Kind: rule.AboutTask, ID: id, Row: postRow{Kind: rule.ThreadPath, Path: t.Path, Sender: author}}, nil
}

// classify answers the root m under id as a ref of kind want names it.
func classify(m *postRow, id int64, want rule.AboutKind, postTakesPoll bool) (resolved, error) {
	kind := rule.AboutPost
	if m.Poll != nil {
		kind = rule.AboutPoll
	}
	switch {
	case m.Status == rule.StatusOpened || m.Status == rule.StatusPromoted:
		return resolved{}, mismatch(rule.AboutTask, m.Opens[0])
	case kind == rule.AboutPoll && want == rule.AboutPost && !postTakesPoll:
		return resolved{}, mismatch(rule.AboutPoll, id)
	case kind == rule.AboutPost && want == rule.AboutPoll:
		return resolved{}, mismatch(rule.AboutPost, id)
	case kind == rule.AboutPost && m.Kind != rule.ThreadPath:
		return resolved{}, rootErr(store.ErrRootElsewhere)
	}
	return resolved{Row: *m, Kind: kind, ID: id}, nil
}

// livePost is the posts table's row id, refused root_unknown when it is
// missing or a tombstone.
func livePost(r *bolttable.ReadTx, id int64) (postRow, error) {
	m, found, err := posts.Get(r, id)
	switch {
	case err != nil:
		return postRow{}, err
	case !found || m.Removal != nil:
		return postRow{}, rootErr(store.ErrRootUnknown)
	}
	return m, nil
}

// storedPost is the posts table's row id, a tombstone included, refused
// root_unknown when it is missing.
func storedPost(r *bolttable.ReadTx, id int64) (postRow, error) {
	m, found, err := posts.Get(r, id)
	switch {
	case err != nil:
		return postRow{}, err
	case !found:
		return postRow{}, rootErr(store.ErrRootUnknown)
	}
	return m, nil
}

func rootErr(err error) error { return &store.RootError{Err: err} }

func mismatch(kind rule.AboutKind, id int64) error {
	return &store.RootError{Err: store.ErrRootKindMismatch, Root: &store.RootRef{Kind: kind, ID: ids.Root(id)}}
}

// checkBallot refuses voter's ballot of choice in poll at now: a closed
// poll, a voter the poll did not reach (a parent's copy is not the
// delegate's delivery), an option the poll lacks and a second live ballot.
func checkBallot(r *bolttable.ReadTx, poll *resolved, voter int64, choice string, now time.Time) error {
	p := poll.Row.Poll
	if !now.Before(p.ClosesAt) {
		return &store.RootError{Err: store.ErrPollClosed, ClosesAt: p.ClosesAt}
	}
	if voter != poll.Row.Sender {
		d, found, err := deliveries.Get(r, deliveryKey{Table: tablePosts, ID: poll.ID, Who: voter})
		if err != nil {
			return err
		}
		if !found || d.Via != 0 {
			return rootErr(store.ErrPollUnreached)
		}
	}
	if choice == "" {
		return errors.New("product: a ballot with no choice")
	}
	if !slices.Contains(p.Options, choice) {
		return &store.RootError{Err: store.ErrPollChoiceUnknown, Options: slices.Clone(p.Options)}
	}
	hit, found, err := ballotsByVoter.Lookup(r, ballotKey(poll.ID, voter))
	if err == nil && found {
		_, found, err = ballotsByVoter.Row(r, hit)
	}
	if err != nil || !found {
		return err
	}
	return &store.RootError{Err: store.ErrPollVoted, Ballot: &ids.MessageRef{Kind: ids.MessagePost, ID: ids.Message(hit.RowKey)}}
}

// comments is root's comments in posting order, each with its key.
func comments(r *bolttable.ReadTx, kind rule.AboutKind, root int64) ([]keyedPost, error) {
	var out []keyedPost
	err := postsByAbout.Scan(r, bolttable.Range{Prefix: aboutPrefix(kind, root)}, func(hit bolttable.IndexHit[int64]) (bool, error) {
		m, found, err := postsByAbout.Row(r, hit)
		if err != nil || !found {
			return err == nil, err
		}
		out = append(out, keyedPost{postRow: m, id: hit.RowKey})
		return true, nil
	})
	return out, err
}

// keyedPost is a posts table row under its id.
type keyedPost struct {
	postRow
	id int64
}

// commentCount is root's live agent comments: its server comments and
// tombstones are not counted.
func commentCount(r *bolttable.ReadTx, kind rule.AboutKind, root int64) (int, error) {
	cs, err := comments(r, kind, root)
	n := 0
	for i := range cs {
		if cs[i].Status == "" && cs[i].Removal == nil {
			n++
		}
	}
	return n, err
}

// tally is poll's live counts in declared order.
func tally(r *bolttable.ReadTx, poll int64, options []string) ([]rule.OptionCount, error) {
	cs, err := comments(r, rule.AboutPoll, poll)
	var bs []rule.Ballot
	for i := range cs {
		if cs[i].Status == "" {
			bs = append(bs, rule.Ballot{Choice: cs[i].Choice, Live: cs[i].Removal == nil})
		}
	}
	return rule.Tally(options, bs), err
}

// follows reports whether who follows the root of kind and id.
func follows(r *bolttable.ReadTx, who int64, kind rule.AboutKind, root int64) (bool, error) {
	target := rule.Target{Kind: rule.TargetPost, Key: itoa(root)}
	if kind == rule.AboutTask {
		target = taskTarget(root)
	}
	_, found, err := subscriptions.Get(r, subKey{Target: target, Who: who, Reason: rule.ReasonFollow})
	return found, err
}
