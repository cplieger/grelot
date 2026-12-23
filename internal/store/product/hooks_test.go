package product

import (
	"errors"
	"testing"
	"time"

	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/store"
)

func TestSessionEndShortensTheLease(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	renewFor(t, tf, ada.ID, 8*time.Hour)
	if err := tf.Hooks().Lifecycle(t.Context(), ada.ID, store.EventSessionEnd, ""); err != nil {
		t.Fatalf("session_end: %v", err)
	}
	me, err := tf.Agents().Me(t.Context(), store.MeQuery{KeyID: "k1", Session: "s1"})
	if want := tf.now().Add(time.Hour); err != nil || !me.LeaseEnd.Equal(want) {
		t.Errorf("after session_end the lease ends %v, %v; want %v", me.LeaseEnd, err, want)
	}
	t.Run("a shorter lease stays", func(t *testing.T) {
		bob := register(t, tf, "k1", "s2", "bob")
		renewFor(t, tf, bob.ID, 20*time.Minute)
		if err := tf.Hooks().Lifecycle(t.Context(), bob.ID, store.EventSessionEnd, ""); err != nil {
			t.Fatal(err)
		}
		me, _ := tf.Agents().Me(t.Context(), store.MeQuery{KeyID: "k1", Session: "s2"})
		if want := tf.now().Add(20 * time.Minute); !me.LeaseEnd.Equal(want) {
			t.Errorf("the lease ends %v, want %v", me.LeaseEnd, want)
		}
	})
	t.Run("only a renewal restores it", func(t *testing.T) {
		renewFor(t, tf, ada.ID, 4*time.Hour)
		tf.clock.advance(2 * time.Hour)
		if _, err := act(t, tf, "k1", "s1"); err != nil {
			t.Errorf("the renewed identity does not act: %v", err)
		}
	})
}

func TestTurnEventsWriteNothing(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	for _, e := range []store.LifecycleEvent{store.EventTurnStart, store.EventTurnEnd} {
		if err := tf.Hooks().Lifecycle(t.Context(), ada.ID, e, ""); err != nil {
			t.Errorf("%s: %v", e, err)
		}
	}
	if err := tf.Hooks().Lifecycle(t.Context(), ada.ID, store.EventSubagentStop, ""); err != nil {
		t.Errorf("subagent_stop on an identity that is no delegate: %v", err)
	}
	me, _ := tf.Agents().Me(t.Context(), store.MeQuery{KeyID: "k1", Session: "s1"})
	if me.State != store.StateLive || !me.LeaseEnd.Equal(testStart.Add(defaultLease)) {
		t.Errorf("after the turn events and subagent_stop ada reads %s until %v", me.State, me.LeaseEnd)
	}
}

func TestDelegateEndsAtItsSessionsEnd(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s-ada", "ada")
	spawn := func(secret, session string) store.Identity {
		t.Helper()
		if _, err := tf.Agents().Delegate(t.Context(), &store.Grant{Label: ids.Name("d" + secret), TTL: 30 * time.Minute, Link: store.HashLink(secret), Parent: ada.ID}); err != nil {
			t.Fatal(err)
		}
		got, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink(secret)), KeyID: "k1", Session: session})
		if err != nil {
			t.Fatal(err)
		}
		return got.Identity
	}
	sub := spawn("one", "s-sub")
	if err := tf.Hooks().Lifecycle(t.Context(), sub.ID, store.EventSubagentStop, ""); err != nil {
		t.Fatalf("subagent_stop: %v", err)
	}
	if _, err := act(t, tf, "k1", "s-sub"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the stopped delegate still acts: %v", err)
	}
	other := spawn("two", "s-other")
	if err := tf.Hooks().Lifecycle(t.Context(), ada.ID, store.EventSessionEnd, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := act(t, tf, "k1", "s-other"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the parent's session_end left delegate %d acting: %v", other.ID, err)
	}
}
