//go:build linux

package store

import (
	"context"

	"github.com/cplieger/go/sqlitestore"
)

// DB is the file, for tests that let it fail or put rows into it that no call of
// today can make.
func (s *Store) DB() *sqlitestore.DB { return s.db }

// Part is the tables.
func Part() sqlitestore.Part { return part }

// Restore puts a backup in the place of the file.
func Restore(ctx context.Context, c Config, backup string) error {
	return sqlitestore.Restore(ctx, c.library(), sqlitestore.Restoring{File: fileName, Backup: backup})
}
