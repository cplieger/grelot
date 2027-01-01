//go:build linux

package store

import (
	"context"
	"errors"
	"slices"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/settingsapi"
)

// Conditions are what is wrong with the files now. unasked are the codes of which nobody can tell, and err says why.
func (s *Store) Conditions(ctx context.Context) (all []health.Condition, unasked []string, err error) {
	for _, file := range []string{FileName, PeopleName} {
		db, lost := s.set.DB(file)
		if lost != nil {
			continue // which is a condition of the server
		}
		st, failed := db.State(ctx)
		all, unasked, err = append(all, st.Conditions...), append(unasked, st.Unasked...), errors.Join(err, failed, st.Why)
	}
	ours, failed := s.ofSettings(ctx)
	if failed != nil {
		unasked = append(unasked, slices.Concat(settingsapi.ConditionCodes(), settings.ConditionCodes()).Names()...)
	}
	return append(all, ours...), unasked, errors.Join(err, failed)
}
