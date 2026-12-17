package product

import (
	"context"
	"strconv"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// Messages is the file's message store for the server.
type Messages struct{ f *File }

// Messages answers the file's message store.
func (f *File) Messages() *Messages { return &Messages{f: f} }

// Follow sets fl.Who's voluntary follow of fl.Target at fl.Level, in one
// write: a repeat moves its level. A path target covers its subtree. A
// thread target naming no thread, or a direct thread the follower does
// not read (reads), is store.ErrNotFound; a task or post target is
// resolved to its root, a post target naming a comment to the comment's
// root and a poll counting as a post, and refused with a
// *store.RootError when none fits. A follower that is not live is
// store.ErrNotFound.
func (s *Messages) Follow(ctx context.Context, fl store.Follow) error {
	return s.f.update(ctx, func(tx *bolttable.Tx) error {
		r := tx.Read()
		row, found, err := identityAt(r, int64(fl.Who))
		switch {
		case err != nil:
			return err
		case !found || !row.live(nowOf(tx)):
			return store.ErrNotFound
		case fl.Target.Kind == rule.TargetThread:
			if terr := threadReadBy(r, fl.Target.Key, int64(fl.Who)); terr != nil {
				return terr
			}
		case fl.Target.Kind != rule.TargetPath:
			if fl.Target, err = rootTarget(r, fl.Target, int64(fl.Who)); err != nil {
				return err
			}
		}
		return subscriptions.Put(tx, followKey(fl), &subscriptionRow{Level: fl.Level})
	})
}

// Unfollow ends fl.Who's voluntary follow of fl.Target, in one write; a
// missing one changes nothing. A row of another reason stays. A task or
// post target resolves as Follow's does.
func (s *Messages) Unfollow(ctx context.Context, fl store.Follow) error {
	return s.f.update(ctx, func(tx *bolttable.Tx) error {
		if k := fl.Target.Kind; k == rule.TargetTask || k == rule.TargetPost {
			var err error
			if fl.Target, err = rootTarget(tx.Read(), fl.Target, int64(fl.Who)); err != nil {
				return err
			}
		}
		_, err := subscriptions.Delete(tx, followKey(fl))
		return err
	})
}

// rootTarget is the root a task or post target names as who names it, as
// a follow row targets it.
func rootTarget(r *bolttable.ReadTx, t rule.Target, who int64) (rule.Target, error) {
	id, err := strconv.ParseInt(t.Key, 10, 64)
	if err != nil || id < 1 {
		return rule.Target{}, rootErr(store.ErrRootUnknown)
	}
	about := store.About{Kind: rule.AboutPost, ID: id}
	if t.Kind == rule.TargetTask {
		about.Kind = rule.AboutTask
	}
	root, err := resolveRoot(r, about, who, true)
	if err != nil {
		return rule.Target{}, err
	}
	return rule.Target{Kind: t.Kind, Key: itoa(root.ID)}, nil
}

// threadReadBy answers store.ErrNotFound unless key is the id of a thread
// who reads, as history does: a direct thread is read by its two sides
// and @user alone.
func threadReadBy(r *bolttable.ReadTx, key string, who int64) error {
	id, err := strconv.ParseInt(key, 10, 64)
	if err != nil {
		return store.ErrNotFound
	}
	th, found, err := threads.Get(r, id)
	if err == nil && (!found || !reads(&th, who)) {
		return store.ErrNotFound
	}
	return err
}

func followKey(fl store.Follow) subKey {
	return subKey{Target: fl.Target, Who: int64(fl.Who), Reason: rule.ReasonFollow}
}

// setWorkPaths makes who's work rows the paths ps, at level mentions,
// deleting the rows of paths it no longer works on.
func setWorkPaths(tx *bolttable.Tx, who int64, ps []ids.WorkPath) error {
	keep := map[string]bool{}
	for _, p := range ps {
		keep[string(p)] = true
	}
	var gone []subKey
	err := subscriptionRows(tx.Read(), who, func(k subKey) {
		if k.Reason == rule.ReasonWork && !keep[k.Target.Key] {
			gone = append(gone, k)
		}
	})
	if err != nil {
		return err
	}
	for _, k := range gone {
		if _, err := subscriptions.Delete(tx, k); err != nil {
			return err
		}
	}
	for p := range keep {
		k := subKey{Target: rule.Target{Kind: rule.TargetPath, Key: p}, Who: who, Reason: rule.ReasonWork}
		if err := subscriptions.Put(tx, k, &subscriptionRow{Level: rule.LevelMentions}); err != nil {
			return err
		}
	}
	return nil
}

// subscriptionRows calls fn with the key of every subscription of who.
func subscriptionRows(r *bolttable.ReadTx, who int64, fn func(subKey)) error {
	return subscriptionsOf.Scan(r, bolttable.Exact(ordkey.AppendInt64(nil, who)), func(hit bolttable.IndexHit[subKey]) (bool, error) {
		_, found, err := subscriptionsOf.Row(r, hit)
		if found {
			fn(hit.RowKey)
		}
		return err == nil, err
	})
}

// dropRows deletes every subscription and follow hint of who, which its
// retirement ends.
func dropRows(tx *bolttable.Tx, who int64) error {
	var subs []subKey
	if err := subscriptionRows(tx.Read(), who, func(k subKey) { subs = append(subs, k) }); err != nil {
		return err
	}
	for _, k := range subs {
		if _, err := subscriptions.Delete(tx, k); err != nil {
			return err
		}
	}
	var hints []hintKey
	err := followHints.Scan(tx.Read(), bolttable.Range{Prefix: ordkey.AppendInt64(nil, who)}, func(k hintKey, _ *hintRow) (bool, error) {
		hints = append(hints, k)
		return true, nil
	})
	if err != nil {
		return err
	}
	for _, k := range hints {
		if _, err := followHints.Delete(tx, k); err != nil {
			return err
		}
	}
	return nil
}
