//go:build linux

package store

import "context"

// item is an item the reader can read. It does not say whether one is there that
// the reader cannot.
func (w work) item(_ context.Context, _, id int64) (int64, error) {
	return 0, refuse(NotFound, "there is no item %d that you can read", id)
}
