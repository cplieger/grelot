//go:build linux

package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// keys are those that there are when a machine comes with a new one.
func keys(there ...string) func(context.Context) ([]string, error) {
	return func(context.Context) ([]string, error) { return there, nil }
}

// machine is the number of a machine.
func (h *home) machine(name string) int64 {
	h.t.Helper()
	id, err := h.Machine(h.t.Context(), "key of "+name, name, keys())
	if err != nil {
		h.t.Fatalf("Machine(%q): %v", name, err)
	}
	return id
}

// on is a session on a machine.
func (h *home) on(machine, session string) store.Session {
	h.t.Helper()
	return store.Session{Machine: h.machine(machine), Tool: "claude", ID: session}
}

// agent registers a name in a session of the same name on the machine "one".
func (h *home) agent(name string, paths ...string) int64 {
	h.t.Helper()
	return h.agentOn("one", name, paths...)
}

func (h *home) agentOn(machine, name string, paths ...string) int64 {
	h.t.Helper()
	a, err := h.Register(h.t.Context(), h.on(machine, name), store.Details{Name: name, Description: "works", Paths: at(paths...)})
	if err != nil {
		h.t.Fatalf("register %s: %v", name, err)
	}
	return a.ID
}

// watched says that a watcher runs in a session.
func (h *home) watched(on store.Session) error {
	h.t.Helper()
	_, err := h.Reachable(h.t.Context(), on)
	return err
}

// who is one agent as others see it.
func (h *home) who(name string) store.Agent {
	h.t.Helper()
	all, err := h.Who(h.t.Context(), rule.User, store.Filter{Name: name})
	if err != nil || len(all) != 1 {
		h.t.Fatalf("Who(%q) = %d agents, %v, want one", name, len(all), err)
	}
	return all[0]
}

// at are paths without a working copy.
func at(paths ...string) []store.Place {
	all := make([]store.Place, len(paths))
	for i, p := range paths {
		all[i].Path = p
	}
	return all
}

func names(all []store.Agent) []string {
	out := make([]string, len(all))
	for i, a := range all {
		out[i] = a.Name
	}
	return out
}

// refused fails unless err is a refusal with this code.
func refused(t testing.TB, err error, code errcode.Code) {
	t.Helper()
	if e, ok := errors.AsType[*store.Error](err); !ok || e.Code != code {
		t.Errorf("the error is %v, want the refusal %s", err, code)
	}
}

// says fails unless err is a refusal with this code and just these facts.
func says(t testing.TB, err error, code errcode.Code, want store.Facts) {
	t.Helper()
	refused(t, err, code)
	if e, ok := errors.AsType[*store.Error](err); ok && e.Facts != want {
		t.Errorf("%s says %+v, want %+v", code, e.Facts, want)
	}
}

func ok(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
