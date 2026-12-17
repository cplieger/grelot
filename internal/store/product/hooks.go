package product

import (
	"context"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/store"
)

// Hooks is the file's half of the session and turn hooks.
type Hooks struct{ f *File }

// Hooks answers the file's half of the hooks.
func (f *File) Hooks() *Hooks { return &Hooks{f: f} }

// Lifecycle applies event to the identity id in one write. session_end
// marks its session ended, ends its delegates and brings its lease to at
// most an hour from now; subagent_stop retires it when it is a delegate
// registered from a session of its own. The turn events write nothing:
// the turn gates only wakes and pushes, which this build does not send.
func (s *Hooks) Lifecycle(ctx context.Context, id ids.Identity, event store.LifecycleEvent, _ string) error {
	if event != store.EventSessionEnd && event != store.EventSubagentStop {
		return nil
	}
	return s.f.update(ctx, func(tx *bolttable.Tx) error {
		now := nowOf(tx)
		row, found, err := identityAt(tx.Read(), int64(id))
		switch {
		case err != nil:
			return err
		case !found || !row.live(now):
			return store.ErrNotFound
		case event == store.EventSubagentStop:
			if row.Parent == 0 || row.Session == "" {
				return nil
			}
			return retire(tx, &row, now, store.FreedSessionEnded)
		}
		if err := endDelegates(tx, row.id, now, store.FreedSessionEnded); err != nil {
			return err
		}
		row.Ended = true
		if limit := now.Add(endedLease); row.LeaseEnd.After(limit) {
			row.LeaseEnd = limit
		}
		return putIdentity(tx, &row)
	})
}
