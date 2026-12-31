//go:build linux

package store

import (
	"context"
	"errors"
	"slices"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore"
)

// Conditions are what is wrong with the files now. unasked are the codes of which nobody can tell, and err says why.
func (s *Store) Conditions(ctx context.Context) (all []health.Condition, unasked []string, err error) {
	for _, file := range []string{FileName, PeopleName} {
		db, lost := s.set.DB(file)
		if lost != nil {
			continue // which is a condition of the server
		}
		st, failed := db.State(ctx)
		all, unasked, err = append(all, st.Conditions...), append(unasked, st.Unasked...), errors.Join(err, failed)
		if file == FileName && failed == nil {
			all = append(all, s.size(&st)...)
		}
	}
	return all, unasked, err
}

// size is that the store has little room left below its limit, which the library does not know, see [Store.Limit].
func (s *Store) size(st *sqlitestore.State) []health.Condition {
	most, used, code := s.most.Load(), st.Bytes-st.FreeBytes, ""
	switch {
	case most == 0:
	case used >= most:
		code = sqlitestore.CondFull
	case used >= most/10*8:
		code = sqlitestore.CondNearFull
	}
	codes := sqlitestore.ConditionCodes()
	i := slices.IndexFunc(codes, func(c health.Code) bool { return c.Name == code })
	if i < 0 {
		return nil
	}
	c := health.Condition{Code: code, ID: FileName, Level: codes[i].Level}
	c.Facts.SetNumber("in_use_bytes", float64(used))
	c.Facts.SetNumber("max_bytes", float64(most))
	return []health.Condition{c}
}
