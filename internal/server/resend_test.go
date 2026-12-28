//go:build linux

package server

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
	"github.com/cplieger/go/masked"
	"github.com/cplieger/go/sealed/v2"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// resend plays a client whose answer to a write is lost, against a server that starts again in
// between. made is what is there before.
func resend(t *testing.T, made func(*lab), w *httpwiretest.Rewrite) {
	t.Helper()
	dir, key := t.TempDir(), sealed.NewEphemeral()
	var open *store.Store
	end := func() {
		if open != nil {
			if err := open.Close(context.WithoutCancel(t.Context())); err != nil {
				t.Error(err)
			}
		}
	}
	defer func() { end() }()
	w.Start = func() *httpwire.API {
		first := open == nil
		end()
		quiet := slog.New(slog.DiscardHandler)
		var err error
		if open, err = store.Open(t.Context(), store.Config{Dir: dir, Version: "test", Logger: quiet}); err != nil {
			t.Fatal(err)
		}
		s, err := New(Config{Store: open, Key: masked.NewSecret("test-key"), Sealer: key, Version: "test", Logger: quiet})
		if err != nil {
			t.Fatal(err)
		}
		if first {
			made(&lab{Server: s, t: t})
		}
		return s.api
	}
	httpwiretest.Resend(t, w)
}

// with is a request with one header set, or taken away when the value is empty.
func with(r *http.Request, name, value string) *http.Request {
	r = r.Clone(r.Context())
	r.Header.Set(name, value)
	if value == "" {
		r.Header.Del(name)
	}
	return r
}

// "A save whose answer was lost is sent again by itself and lands once", also after a restart.
func TestResend(t *testing.T) {
	l := &lab{t: t}
	asks := func(who, method, path string, body any) *http.Request { return l.request(who, method, path, body) }
	scouts := func(method, path string, body any) *http.Request {
		return with(asks("ann", method, path, body), wire.HeaderAs, "scout")
	}
	twoMachines := func(l *lab) {
		l.register("ann")
		r := with(l.request("ann", "POST", "/api/register", wire.Register{Name: "far", Description: "works"}), wire.HeaderMachine, "two")
		httpwiretest.Contract(l.t, l.api, []httpwiretest.Case{{Row: "agents.register", Request: r}})
		say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{Path: "/workspace/x", Title: "a title", Text: "a text"})
	}
	onAnotherMachine := func(r *http.Request) *http.Request { return with(r, wire.HeaderMachine, "two") }
	reads := []*http.Request{asks("ann", "GET", "/api/items/1", nil), asks("ann", "GET", "/api/items?by=ann", nil), asks("ann", "GET", "/api/items?at=/workspace/x", nil)}
	for name, w := range map[string]*httpwiretest.Rewrite{
		"a new item": {
			Write:  asks("ann", "POST", "/api/items", wire.NewItem{Path: "/workspace/x", Title: "said once"}),
			Change: asks("ann", "POST", "/api/items", wire.NewItem{Path: "/workspace/x", Title: "said otherwise"}),
			Other:  onAnotherMachine, Reads: reads,
		},
		"an answer": {
			Write:  asks("ann", "POST", "/api/items", wire.NewItem{Answers: 1, Text: "said once"}),
			Change: asks("ann", "POST", "/api/items", wire.NewItem{Answers: 1, Text: "said otherwise"}),
			Other:  onAnotherMachine, Reads: reads,
		},
	} {
		t.Run(name, func(t *testing.T) { resend(t, twoMachines, w) })
	}
	t.Run("a change of a message", func(t *testing.T) {
		resend(t, func(l *lab) {
			l.register("ann")
			r := with(l.request("ann", "POST", "/api/items", wire.NewItem{Path: "/workspace/x", Title: "a title", Text: "a text"}), wire.HeaderAs, "scout")
			httpwiretest.Contract(l.t, l.api, []httpwiretest.Case{{Row: "items.create", Request: r}})
		}, &httpwiretest.Rewrite{
			Write:  scouts("PUT", "/api/items/1", wire.ChangeItem{Text: new(wire.Text("another text"))}),
			Change: scouts("PUT", "/api/items/1", wire.ChangeItem{Text: new(wire.Text("a third text"))}),
			Other:  func(r *http.Request) *http.Request { return with(r, wire.HeaderAs, "") }, // an agent speaks for its helper
			Reads:  reads,
			Beside: []*http.Request{scouts("POST", "/api/items", wire.NewItem{Answers: 1, Text: "an answer"})},
		})
	})
}
