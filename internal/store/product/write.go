package product

import (
	"context"
	"errors"
	"fmt"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/store"
)

// update runs fn in one write transaction, bound to one reading of the
// clock, and sorts its answer into bolttable's four outcomes. A refusal fn
// answers rolls back everything fn wrote before it, so it commits nothing.
// A call whose admitted binding has ended (stillActing) is refused before
// fn runs.
func (f *File) update(ctx context.Context, fn func(*bolttable.Tx) error) error {
	err := f.live.Update(ctx, func(tx *bolttable.Tx) error {
		now := f.now()
		if err := tx.SetOp(bolttable.Op{Now: now}); err != nil {
			return err
		}
		if err := stillActing(ctx, tx.Read(), now); err != nil {
			return err
		}
		return fn(tx)
	})
	return f.outcome(err)
}

// view runs fn in one read transaction; a call whose admitted binding has
// ended (stillActing) is refused before fn runs.
func (f *File) view(ctx context.Context, fn func(*bolttable.ReadTx) error) error {
	err := f.live.View(ctx, func(r *bolttable.ReadTx) error {
		if err := stillActing(ctx, r, f.now()); err != nil {
			return err
		}
		return fn(r)
	})
	if errors.Is(err, bolttable.ErrClosed) || errors.Is(err, bolttable.ErrWriteFenced) {
		return unavailable(err)
	}
	return err
}

// outcome is a write's answer as the server reads it: a refusal as fn
// returned it, a call that could not begin as store.ErrUnavailable, and a
// commit whose outcome is unknown ending the process once.
func (f *File) outcome(err error) error {
	switch bolttable.WriteOutcome(err) {
	case bolttable.OutcomeCommitted:
		return nil
	case bolttable.OutcomeRefused:
		if errors.Is(err, bolttable.ErrClosed) {
			return unavailable(err)
		}
		return err
	case bolttable.OutcomeCorruptRow:
		f.log.Error("store.row.corrupt", "error_type", "corrupt")
		return err
	case bolttable.OutcomeWriteFault:
		// Classified below, with an unknown commit and a fenced write.
	}
	switch {
	case errors.Is(err, bolttable.ErrCommitUnknown):
		f.log.Error("store.commit.unknown", "error_type", "commit_unknown")
		f.once.Do(func() { f.fatal(err) })
	case errors.Is(err, bolttable.ErrWriteFenced):
		return unavailable(err)
	default:
		class, _ := bolttable.OutageClass(err)
		f.log.Error("store.write.failed", "error_type", string(class))
	}
	return err
}

func unavailable(err error) error {
	return fmt.Errorf("%w: %w", store.ErrUnavailable, err)
}

// nextID is t's next id, refused past ids.Max, the largest id a JSON
// number holds exactly.
func nextID[K, V any](tx *bolttable.Tx, t *bolttable.Table[K, V], name string) (int64, error) {
	id, err := t.NextID(tx)
	if err != nil {
		return 0, err
	}
	if id > ids.Max {
		return 0, fmt.Errorf("product: %s ids are spent", name)
	}
	return int64(id), nil
}
