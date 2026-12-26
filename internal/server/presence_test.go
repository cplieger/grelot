//go:build linux

package server

import (
	"net/http"
	"testing"
	"time"
)

func TestPresence_onlineWhileAWaitIsOpenAndFor90sAfter(t *testing.T) {
	p := newPresence()
	const id = 7
	if p.online(id, testNow) {
		t.Error("online before any wait")
	}
	older := p.opened(id, sessA, testNow)
	if !p.online(id, testNow.Add(10*time.Minute)) {
		t.Error("offline while a wait is open")
	}
	newer := p.opened(id, sessA, testNow)
	p.closed(older, testNow, false)
	if !p.online(id, testNow.Add(time.Hour)) {
		t.Error("offline while the newer wait still holds after the replaced one closed")
	}
	p.closed(newer, testNow, false)
	if !p.online(id, testNow.Add(89*time.Second)) {
		t.Error("offline 89 s after the last wait closed")
	}
	if p.online(id, testNow.Add(90*time.Second)) {
		t.Error("online 90 s after the last wait closed")
	}
	if p.online(id+1, testNow) {
		t.Error("another identity online")
	}
}

func TestPresence_aRestoredCloseLeavesNoOnlineBridge(t *testing.T) {
	p := newPresence()
	const id = 7
	older := p.opened(id, sessA, testNow)
	newer := p.opened(id, sessA, testNow)
	p.closed(newer, testNow, true)
	if !p.online(id, testNow.Add(time.Hour)) {
		t.Error("offline while the older wait still holds after the restored one closed")
	}
	p.closed(older, testNow, false)
	if p.online(id, testNow) {
		t.Error("online once the replaced older wait closed after the restored newer one")
	}
	p.closed(p.opened(id, sessA, testNow), testNow, true)
	if p.online(id, testNow) {
		t.Error("online at the instant its last wait closed restored")
	}
}

func TestPresence_aTurnIsKeptOnlyOnceTheStopHookWasSeen(t *testing.T) {
	p := newPresence()
	const id = 7
	p.turnSet(id, testNow)
	if _, open := p.turnOpen(id, testNow); open {
		t.Error("a turn is open for an identity whose stop hook was never seen")
	}
	p.sawStop(id)
	p.turnSet(id, testNow)
	if until, open := p.turnOpen(id, testNow.Add(time.Minute)); !open || !until.Equal(testNow.Add(5*time.Minute)) {
		t.Errorf("turnOpen = %v, %v; want open until 5 minutes after the prompt", until, open)
	}
	p.registered(id)
	p.turnSet(id, testNow)
	if _, open := p.turnOpen(id, testNow); open {
		t.Error("a turn is open after a new registration, whose stop hook is not seen yet")
	}
}

func TestPresence_aTurnLapses5MinutesAfterTheLastHookAndClosesAtItsEnd(t *testing.T) {
	p := newPresence()
	const id = 7
	p.sawStop(id)
	p.turnSet(id, testNow)
	p.turnSet(id, testNow.Add(2*time.Minute))
	if _, open := p.turnOpen(id, testNow.Add(6*time.Minute)); !open {
		t.Error("closed 4 minutes after the last hold")
	}
	if _, open := p.turnOpen(id, testNow.Add(7*time.Minute)); open {
		t.Error("open 5 minutes after the last hold")
	}
	p.sawStop(id + 1)
	p.turnSet(id+1, testNow.Add(8*time.Minute))
	p.turnSet(id, testNow.Add(8*time.Minute))
	p.turnClosed(id)
	if _, open := p.turnOpen(id, testNow.Add(8*time.Minute)); open {
		t.Error("open after its turn end was reported")
	}
	if _, open := p.turnOpen(id+1, testNow.Add(8*time.Minute)); !open {
		t.Error("another identity's turn closed with it")
	}
}

func TestPresence_theDownNoticeWaitsForTheGap(t *testing.T) {
	p := newPresence()
	const id = 7
	w := p.opened(id, sessA, testNow)
	if p.tellDown(id, testNow.Add(time.Hour)) {
		t.Error("owed while a wait is open")
	}
	p.closed(w, testNow, false)
	if p.tellDown(id, testNow.Add(rewaitGap-time.Second)) {
		t.Error("owed while the watcher may still be starting again")
	}
	if !p.tellDown(id, testNow.Add(rewaitGap)) {
		t.Error("not owed once the gap has passed")
	}
}

func TestPresence_theDownNoticeIsOncePerEpisodeAfterAStandingWait(t *testing.T) {
	p := newPresence()
	const id = 7
	later := testNow.Add(rewaitGap)
	if p.tellDown(id, later) {
		t.Error("owed to an identity that never held a standing wait")
	}
	p.closed(p.opened(id, sessA, testNow), testNow, false)
	if !p.tellDown(id, later) {
		t.Fatal("not owed once its standing wait is gone")
	}
	if p.tellDown(id, later) {
		t.Error("owed twice in one down episode")
	}
	p.closed(p.opened(id, sessA, testNow), testNow, false)
	if !p.tellDown(id, later) {
		t.Error("not owed in the episode after the next standing wait")
	}
	if p.tellDown(id+1, later) {
		t.Error("owed to another identity")
	}
	p.registered(id)
	if p.tellDown(id, later) {
		t.Error("owed after a new registration that held no standing wait")
	}
}

// markStopAndWait gives id a seen stop hook and a held standing wait.
func markStopAndWait(p *presence, id uint64) {
	p.sawStop(id)
	p.closed(p.opened(id, "test:session", testNow), testNow, false)
}

func TestPresence_aNewerStandingWaitReplacesItsSessionsOlderOnes(t *testing.T) {
	p := newPresence()
	const id = 7
	replaced := func(w waitTicket) bool {
		select {
		case <-w.replaced:
			return true
		default:
			return false
		}
	}
	first, other := p.opened(id, sessA, testNow), p.opened(id+1, sessB, testNow)
	second := p.opened(id, sessA, testNow)
	third := p.opened(id, sessA, testNow)
	if !replaced(first) || !replaced(second) || replaced(third) || replaced(other) {
		t.Errorf("replaced first %v, second %v, third %v, another session's %v; want only the first two",
			replaced(first), replaced(second), replaced(third), replaced(other))
	}
	if _, gone := p.next(first); !gone {
		t.Error("next answers the replaced first wait as the newest")
	}
	if _, gone := p.next(third); gone {
		t.Error("next answers the newest wait as replaced")
	}
	n := nudgeJSON{Seq: 9, Count: 1, Attempt: 1}
	if handed, gone := p.handOff(third, n); handed || gone {
		t.Errorf("handOff from the newest = handed %v, replaced %v; want neither", handed, gone)
	}
	if handed, gone := p.handOff(first, n); !handed || !gone {
		t.Errorf("handOff from a replaced wait = handed %v, replaced %v; want both", handed, gone)
	}
	if got, _ := p.next(third); got == nil || *got != n {
		t.Errorf("the newest wait took %v, want the nudge the replaced wait handed it", got)
	}
	if got, _ := p.next(third); got != nil {
		t.Errorf("the newest wait took the handed nudge twice: %v", got)
	}
	for _, w := range []waitTicket{first, second, third, other} {
		p.closed(w, testNow, false)
	}
	if len(p.sessions) != 0 {
		t.Errorf("%d session entries after every wait closed, want none", len(p.sessions))
	}
}

func TestPresence_aWaitForAnotherIdentityTakesNoHandedNudge(t *testing.T) {
	p := newPresence()
	const id = 7
	old := p.opened(id, sessA, testNow)
	moved := p.opened(id+1, sessA, testNow)
	if handed, gone := p.handOff(old, nudgeJSON{Seq: 9, Count: 1, Attempt: 1}); handed || !gone {
		t.Errorf("handOff = handed %v, replaced %v; want replaced and nothing handed", handed, gone)
	}
	if got, gone := p.next(moved); got != nil || gone {
		t.Errorf("next = %v, replaced %v; want no nudge of the identity the session left", got, gone)
	}
}

func TestRegistration_startsTheSessionMarksAfresh(t *testing.T) {
	afresh := func(t *testing.T, h *harness, id uint64) {
		t.Helper()
		if m := h.srv.presence.get(id); m.stopSeen || m.held {
			t.Errorf("stop seen %v, standing wait held %v; want neither after the registration", m.stopSeen, m.held)
		}
	}
	t.Run("a register from the identity's own session keeps them", func(t *testing.T) {
		h := newHarness(t)
		h.mustRegister(sessA, "grelot-dev")
		id := h.idOf(sessA)
		markStopAndWait(h.srv.presence, id)
		if r := h.as(sessA, http.MethodPost, "/v1/register", registerBody("grelot-dev", "6h")); r.status != http.StatusOK {
			t.Fatalf("register again: %d %s", r.status, r.raw)
		}
		if m := h.srv.presence.get(id); !m.stopSeen || !m.held {
			t.Errorf("stop seen %v, held %v; want both kept", m.stopSeen, m.held)
		}
	})
	t.Run("a take-over", func(t *testing.T) {
		h := newHarness(t)
		h.mustRegister(sessA, "grelot-dev")
		id := h.idOf(sessA)
		markStopAndWait(h.srv.presence, id)
		body := registerBody("grelot-dev", "6h")
		body["take_over"] = true
		if r := h.as(sessB, http.MethodPost, "/v1/register", body); r.status != http.StatusCreated || r.body["moved"] != true {
			t.Fatalf("take-over: %d %s", r.status, r.raw)
		}
		afresh(t, h, id)
	})
	t.Run("a revival", func(t *testing.T) {
		h := newHarness(t)
		h.mustRegister(sessA, "grelot-dev")
		id := h.idOf(sessA)
		markStopAndWait(h.srv.presence, id)
		h.clk.advance(7 * time.Hour)
		if r := h.as(sessA, http.MethodPost, "/v1/revive", reviveBody("", "2h")); r.status != http.StatusOK {
			t.Fatalf("revive: %d %s", r.status, r.raw)
		}
		afresh(t, h, id)
	})
}

func TestPresence_countsInTurnWaits(t *testing.T) {
	p := newPresence()
	const id = 7
	holds := func(id uint64) bool {
		_, ok := p.inTurnHolds(id, 1, testNow)
		return ok
	}
	p.inTurnOpened(id)
	p.inTurnOpened(id)
	p.inTurnClosed(id, 0, testNow)
	if !holds(id) {
		t.Error("closed while one of two in-turn waits is still open")
	}
	p.inTurnClosed(id, 0, testNow)
	if holds(id) {
		t.Error("open after both closed")
	}
	if holds(id + 1) {
		t.Error("another identity's in-turn wait open")
	}
}

func TestPresence_messagesAnInTurnWaitReturnedWaitForTheirAck(t *testing.T) {
	p := newPresence()
	const id = 7
	p.inTurnOpened(id)
	p.inTurnClosed(id, 5, testNow)
	if until, ok := p.inTurnHolds(id, 5, testNow.Add(29*time.Second)); !ok || !until.Equal(testNow.Add(30*time.Second)) {
		t.Errorf("inTurnHolds(seq 5, 29 s on) = %v, %v; want held until 30 s after the return", until, ok)
	}
	if _, ok := p.inTurnHolds(id, 5, testNow.Add(30*time.Second)); ok {
		t.Error("held 30 s after the return")
	}
	if _, ok := p.inTurnHolds(id, 6, testNow); ok {
		t.Error("held messages newer than what the wait returned")
	}
}

// The watcher that replaces an exiting one polls on, so the older wait's
// nudge, whenever it is recorded, leaves no exit behind.
func TestPresence_aReplacedWaitsExitIsNotItsSuccessors(t *testing.T) {
	const id = 7
	for name, tc := range map[string]struct {
		session string
		gap     bool // the successor is between two polls when the exit is recorded
	}{
		"replaced in its session":                 {session: sessA},
		"replaced in its session, between polls":  {session: sessA, gap: true},
		"beside a wait another session took over": {session: sessB},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPresence()
			older := p.opened(id, sessA, testNow)
			newer := p.opened(id, tc.session, testNow)
			if tc.gap {
				p.closed(newer, testNow, false)
				p.exiting(older)
				p.closed(older, testNow, false)
			} else {
				p.exiting(older)
				p.closed(older, testNow, false)
				p.closed(newer, testNow, false)
			}
			if !p.watches(id, testNow) {
				t.Error("no watcher between two polls of the wait that replaced an exiting one")
			}
		})
	}
	t.Run("alone", func(t *testing.T) {
		p := newPresence()
		w := p.opened(id, sessA, testNow)
		p.exiting(w)
		p.closed(w, testNow, false)
		if p.watches(id, testNow) {
			t.Error("a watcher runs after the only one exited")
		}
	})
}
