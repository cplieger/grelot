//go:build linux

package server

import (
	"log/slog"
	"testing"

	"github.com/cplieger/access/accesswire/accesswiretest"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/storewire"
	"github.com/cplieger/grelot/docs"
	"github.com/cplieger/grelot/internal/people"
)

// Each call of the table is answered as its row says, to nobody, a person, one whose sign-in is old, a key, and one that has ended.
func TestAccess_everyRow(t *testing.T) {
	l := newLab(t)
	defer l.end()
	rights := people.Rights()
	table, _, err := Table(new(l.on.config()))
	if err != nil {
		t.Fatal(err)
	}
	httpwiretest.AccessMatrix(t, table, accesswiretest.Guard(t, rights), accesswiretest.Credentials(t, rights), accesswiretest.Expect,
		httpwire.WithSchema(docs.OpenAPI), httpwire.WithKeyRate(noLimit{}), httpwire.WithLogger(slog.New(slog.DiscardHandler)),
		httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: storewire.Answers(func(string) (*sqlitestore.DB, error) { return l.store.DB(), nil })}), httpwire.WithSealer(sealed.NewEphemeral()),
		httpwire.WithCursorOwner(func(p httpwire.Principal) string { return p.Hint() + p.Credential() }))
}
