//go:build linux

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/grelot/internal/store"
)

func TestStatus_onEveryIdentityResponse(t *testing.T) {
	h := newHarness(t)

	t.Run("a session with no identity gets the register command", func(t *testing.T) {
		r := h.as(sessA, http.MethodGet, "/v1/me", nil)
		if got := r.line(); !strings.HasPrefix(got, "grelot: ") || !strings.Contains(got, "grelot register") || !strings.Contains(got, "--ttl") {
			t.Errorf("status %q, want the register command", got)
		}
	})

	reg := h.as(sessA, http.MethodPost, "/v1/register", registerBody("grelot-dev", "6h"))
	t.Run("the register answer carries the new identity's line", func(t *testing.T) {
		if got, want := reg.line(), "grelot: @grelot-dev · 0 unread · wake: down"; got != want {
			t.Errorf("status %q, want %q", got, want)
		}
	})

	h.mustRegister(sessB, "store-dev")
	h.directPost(sessB, "grelot-dev")
	t.Run("unread messages with their wake count, a quiet join card counted unread only", func(t *testing.T) {
		if got, want := h.as(sessA, http.MethodGet, "/v1/me", nil).line(), "grelot: @grelot-dev · 2 unread (1 wake) · wake: down"; got != want {
			t.Errorf("status %q, want %q", got, want)
		}
	})

	t.Run("a refused request still gets the caller's line", func(t *testing.T) {
		r := h.as(sessC, http.MethodPost, "/v1/register", registerBody("grelot-dev", "6h"))
		if r.status != http.StatusConflict || !strings.Contains(r.line(), "grelot register") {
			t.Errorf("got %d with status %q, want 409 with the register command", r.status, r.line())
		}
	})
}

func TestStatus_remainingTimeOnlyUnderAnHour(t *testing.T) {
	h := newHarness(t)
	if r := h.as(sessA, http.MethodPost, "/v1/register", registerBody("grelot-dev", "45m")); !strings.HasSuffix(r.line(), " · expires in 45 min") {
		t.Errorf("status %q, want it to end with the 45 min left", r.line())
	}
	h.clk.advance(time.Minute)
	h.as(sessA, http.MethodGet, "/v1/inbox", nil)
	if got := h.as(sessA, http.MethodGet, "/v1/me", nil).line(); strings.Contains(got, "expires") {
		t.Errorf("status %q names an expiry after a request, which gives the identity a day", got)
	}
	h.mustRegister(sessB, "store-dev")
	if got := h.as(sessB, http.MethodGet, "/v1/me", nil).line(); strings.Contains(got, "expires") {
		t.Errorf("status %q names the expiry of a 6 h lease", got)
	}
}

func TestStatus_dormantGetsTheReviveOffer(t *testing.T) {
	h := newHarness(t)
	h.mustRegister(sessA, "grelot-dev")
	h.clk.advance(7 * time.Hour)
	r := h.as(sessA, http.MethodGet, "/v1/me", nil)
	if r.status != http.StatusOK || r.str("state") != "dormant" {
		t.Fatalf("GET /v1/me: %d %s, want 200 dormant", r.status, r.raw)
	}
	if got := r.line(); !strings.HasPrefix(got, "grelot: ") || !strings.Contains(got, "grelot revive --ttl") {
		t.Errorf("status %q, want the revive offer", got)
	}
}

func TestStatus_aDelegateIsPullOnly(t *testing.T) {
	h := newHarness(t)
	h.mustRegister(sessA, "grelot-dev")
	g, _, err := h.store.Delegate(t.Context(), store.Keyed{}, &store.Grant{Caller: store.Caller{Session: sessA}, Label: "tests", TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	r := h.request(http.MethodPost, "/v1/register", map[string]any{"delegate": g.Link, "description": "writing the tests"},
		map[string]string{headerSession: sessA})
	if r.status != http.StatusCreated {
		t.Fatalf("register --delegate: %d %s", r.status, r.raw)
	}
	me := h.request(http.MethodGet, "/v1/me", nil, map[string]string{headerSession: sessA, headerAs: g.Handle})
	if got, want := me.line(), "grelot: @grelot-dev/tests · 0 unread · wake: pull only"; got != want {
		t.Errorf("status %q, want %q", got, want)
	}
}

func TestStatus_wakeState(t *testing.T) {
	h := newHarness(t)
	h.mustRegister(sessA, "grelot-dev")
	id := h.idOf(sessA)
	wake := func() string {
		_, after, _ := strings.Cut(h.as(sessA, http.MethodGet, "/v1/me", nil).line(), " · wake: ")
		return after
	}

	t.Run("down with no wait and no push", func(t *testing.T) {
		if got := wake(); got != "down" {
			t.Errorf("wake %q, want down", got)
		}
	})
	h.srv.presence.opened(id, sessA, h.clk.now())
	t.Run("watcher while a standing wait is open", func(t *testing.T) {
		if got := wake(); got != "watcher" {
			t.Errorf("wake %q, want watcher", got)
		}
	})
	h.push.set(id, pushOK)
	t.Run("host push while its push is ok, a wait open or not", func(t *testing.T) {
		if got := wake(); got != "host push" {
			t.Errorf("wake %q, want host push", got)
		}
	})
	h.push.setReading(id, pushReading{state: pushFailing, failing: h.clk.now().Add(-pushGrace + time.Second)})
	t.Run("host push while its failing run is under the grace", func(t *testing.T) {
		if got := wake(); got != "host push" {
			t.Errorf("wake %q, want host push", got)
		}
	})
	h.push.setReading(id, pushReading{state: pushFailing, failing: h.clk.now().Add(-pushGrace)})
	t.Run("watcher once its failing run reaches the grace", func(t *testing.T) {
		if got := wake(); got != "watcher" {
			t.Errorf("wake %q, want watcher", got)
		}
	})
	h.push.setReading(id, pushReading{state: pushOK, failing: h.clk.now().Add(-pushGrace + time.Second), unproven: true})
	t.Run("host push while a retry under the grace is in flight", func(t *testing.T) {
		if got := wake(); got != "host push" {
			t.Errorf("wake %q, want host push", got)
		}
	})
	h.push.setReading(id, pushReading{state: pushOK, failing: h.clk.now().Add(-pushGrace), unproven: true})
	t.Run("watcher while a retry past the grace is in flight", func(t *testing.T) {
		if got := wake(); got != "watcher" {
			t.Errorf("wake %q, want watcher", got)
		}
	})
	h.push.set(id, pushOff)
	t.Run("watcher while push is off", func(t *testing.T) {
		if got := wake(); got != "watcher" {
			t.Errorf("wake %q, want watcher", got)
		}
	})
}

func TestCaller_headers(t *testing.T) {
	h := newHarness(t)
	h.mustRegister(sessA, "grelot-dev")

	t.Run("no session is 400", func(t *testing.T) {
		if r := h.request(http.MethodGet, "/v1/me", nil, nil); r.status != http.StatusBadRequest || !strings.Contains(r.str("error"), "Grelot-Session") {
			t.Errorf("got %d %s, want 400 naming Grelot-Session", r.status, r.raw)
		}
	})
	t.Run("Grelot-As with Grelot-Self is 400", func(t *testing.T) {
		r := h.request(http.MethodGet, "/v1/me", nil, map[string]string{headerSession: sessA, headerAs: "grelot-dev/tests", headerSelf: "1"})
		if r.status != http.StatusBadRequest {
			t.Errorf("got %d %s, want 400", r.status, r.raw)
		}
	})
	t.Run("Grelot-Self other than 1 is 400", func(t *testing.T) {
		if r := h.request(http.MethodGet, "/v1/me", nil, map[string]string{headerSession: sessA, headerSelf: "yes"}); r.status != http.StatusBadRequest {
			t.Errorf("got %d %s, want 400", r.status, r.raw)
		}
	})
	t.Run("Grelot-Self from a session with no delegates acts as its identity", func(t *testing.T) {
		r := h.request(http.MethodGet, "/v1/me", nil, map[string]string{headerSession: sessA, headerSelf: "1"})
		id, _ := r.body["identity"].(map[string]any)
		if r.status != http.StatusOK || id["name"] != "grelot-dev" {
			t.Errorf("got %d %s, want 200 as grelot-dev", r.status, r.raw)
		}
	})
}

func TestStatus_aServedPageNotAckedCarriesTheNoteUntilItIsReadOrGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := buildHarness(t, store.Options{ThreadTTL: 10 * time.Minute}, time.Now)
		h.mustRegister(sessA, "reader")
		h.mustRegister(sessB, "writer")
		noted := func(r *response) bool { return strings.Contains(r.line(), noteUnacked) }
		me := func() *response { return h.as(sessA, http.MethodGet, "/v1/me", nil) }
		h.directPost(sessB, "reader")
		if noted(me()) {
			t.Fatal("the note before any inbox served the message")
		}
		page := h.as(sessA, http.MethodGet, "/v1/inbox", nil)
		if noted(page) {
			t.Errorf("the inbox's own answer %q carries the note on the page it serves", page.line())
		}
		if r := me(); !strings.HasSuffix(r.line(), " · "+noteUnacked) {
			t.Errorf("status %q after a page served and not acked, want the note last", r.line())
		}
		entries := entriesOf(t, page)
		if r := h.as(sessA, http.MethodPost, "/v1/inbox/ack", map[string]any{"upto": map[string]any{"seq": entries[len(entries)-1]["seq"], "token": page.str("token")}}); r.status != http.StatusOK || noted(r) {
			t.Errorf("the ack: %d %q, want 200 with no note", r.status, r.line())
		}

		for _, path := range []string{"/v1/inbox", "/v1/inbox?wait=1s"} {
			h.directPost(sessB, "reader")
			h.as(sessA, http.MethodGet, "/v1/inbox", nil)
			time.Sleep(11 * time.Minute)
			if r := h.as(sessA, http.MethodGet, path, nil); len(entriesOf(t, r)) != 0 {
				t.Fatalf("%s once the served message expired: %s, want an empty page", path, r.raw)
			}
			if r := me(); noted(r) {
				t.Errorf("status %q after an empty %s, want no note: nothing was shown", r.line(), path)
			}
		}
	})
}

func TestStatus_theUnackedNoteNamesNoCommand(t *testing.T) {
	if strings.Contains(noteUnacked, "grelot ") || strings.ContainsAny(noteUnacked, "`@") {
		t.Errorf("note %q names a command: only the client knows which form of the inbox its reader ran", noteUnacked)
	}
}

func TestStatus_aRetryOfAnUnackedPageCarriesTheNoteAndARefusedReadIsOrdinary(t *testing.T) {
	h := newHarness(t)
	h.mustRegister(sessA, "reader")
	h.mustRegister(sessB, "writer")
	noted := func(r *response) bool { return strings.Contains(r.line(), noteUnacked) }
	for range 3 {
		h.directPost(sessB, "reader")
	}
	if first := h.as(sessA, http.MethodGet, "/v1/inbox", nil); noted(first) {
		t.Errorf("the first page's own status %q carries the note", first.line())
	}
	if retry := h.as(sessA, http.MethodGet, "/v1/inbox", nil); !noted(retry) {
		t.Errorf("a retry's own status %q, want the note: the first page is still unread", retry.line())
	}
	if refused := h.as(sessA, http.MethodGet, "/v1/inbox?limit=101", nil); refused.status != http.StatusBadRequest || !noted(refused) {
		t.Errorf("a refused read: %d %q, want 400 with the ordinary status and its note", refused.status, refused.line())
	}
	small := h.as(sessA, http.MethodGet, "/v1/inbox?limit=1", nil)
	entries := entriesOf(t, small)
	if len(entries) != 1 {
		t.Fatalf("a page of one: %s", small.raw)
	}
	ack := map[string]any{"upto": map[string]any{"seq": entries[0]["seq"], "token": small.str("token")}}
	if r := h.as(sessA, http.MethodPost, "/v1/inbox/ack", ack); r.status != http.StatusOK || !noted(r) {
		t.Errorf("the smaller retry's ack: %d %q, want 200 still carrying the note for the earlier page", r.status, r.line())
	}
}

func TestStatus_theUnackedNoteSaysAnEarlierPageIsUnread(t *testing.T) {
	if !strings.HasPrefix(noteUnacked, "messages from an earlier inbox page are still unread") {
		t.Errorf("note %q, want it to say messages from an earlier inbox page are still unread", noteUnacked)
	}
}

func TestInbox_aPagesStatusLineIsItsOwnSnapshot(t *testing.T) {
	h := newHarness(t)
	h.mustRegister(sessA, "reader")
	h.mustRegisterAlone(sessB, "writer")
	h.mustPost(sessB, map[string]any{"agent": "reader"}, "first")
	entriesOf(t, h.as(sessA, http.MethodGet, "/v1/inbox", nil))
	h.mustPost(sessB, map[string]any{"agent": "reader"}, "second")
	c := store.Caller{Session: sessA}
	page, err := h.store.Inbox(t.Context(), c, 0)
	if err != nil || len(page.Entries) != 2 {
		t.Fatalf("Inbox: %d entries, %v, want both", len(page.Entries), err)
	}
	if _, _, err := h.store.Ack(t.Context(), store.Keyed{}, c, page.Entries[0].Seq, page.Token); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.srv.setStatus(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/inbox", http.NoBody), c, pageResponse(&page))
	if got := w.Header().Get(headerStatus); !strings.Contains(got, "@reader · 2 unread") || !strings.Contains(got, noteUnacked) {
		t.Errorf("the page's status line is %q, want its own two unread and the note for the earlier page", got)
	}
}
