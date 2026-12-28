//go:build linux

package store_test

import (
	"testing"

	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/grelot/internal/store"
)

func TestQueries(t *testing.T) {
	h := newHome(t)
	storetest.Queries(t, h.DB(), ".")
	for name, q := range store.Lists() {
		for _, table := range q.Tables {
			t.Run(name+", "+table, func(t *testing.T) { storetest.NoScan(t, h.DB(), table, q.SQL) })
		}
	}
}
