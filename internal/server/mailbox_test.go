//go:build !windows

package server

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

// entriesOf is the entries list of an inbox or history answer.
func entriesOf(t *testing.T, r *response) []map[string]any {
	t.Helper()
	if r.status != http.StatusOK {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	raw, _ := r.body["items"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, e := range raw {
		out = append(out, e.(map[string]any))
	}
	return out
}

// mustRegisterAlone registers name on a work path of its own, so no join
// card reaches another test agent.
func (h *harness) mustRegisterAlone(session, name string) {
	h.t.Helper()
	if r := h.as(session, http.MethodPost, "/v1/register", registerBody(name, "6h", "/workspace/"+name)); r.status != http.StatusCreated {
		h.t.Fatalf("register %s: %d %s", name, r.status, r.raw)
	}
}

func (h *harness) mustPost(session string, to any, subject string) float64 {
	h.t.Helper()
	r := h.as(session, http.MethodPost, "/v1/posts", postBody(to, subject, "a body"))
	if r.status != http.StatusCreated {
		h.t.Fatalf("post %q: %d %s", subject, r.status, r.raw)
	}
	id, _ := r.body["message"].(float64)
	return id
}

func TestInbox_fetchMovesNothingAndTheAckMarksRead(t *testing.T) {
	h := newHarness(t)
	h.mustRegisterAlone(sessA, "reader")
	h.mustRegisterAlone(sessB, "writer")
	h.mustPost(sessB, map[string]any{"agent": "reader"}, "first")
	h.mustPost(sessB, map[string]any{"agent": "reader"}, "second")
	h.clk.advance(2 * time.Minute)
	page := entriesOf(t, h.as(sessA, http.MethodGet, "/v1/inbox", nil))
	again := entriesOf(t, h.as(sessA, http.MethodGet, "/v1/inbox", nil))
	if len(page) != 2 || len(again) != 2 || page[0]["subject"] != "first" || page[1]["from"] != "writer" {
		t.Fatalf("inbox = %v then %v, want both posts twice, oldest first", page, again)
	}
	if one := entriesOf(t, h.as(sessA, http.MethodGet, "/v1/inbox?limit=1", nil)); len(one) != 1 {
		t.Errorf("limit=1 gave %d entries", len(one))
	}
	r := h.as(sessA, http.MethodPost, "/v1/inbox/ack", map[string]any{"upto": page[1]["seq"]})
	if r.status != http.StatusOK || r.body["read"] != page[1]["seq"] {
		t.Fatalf("ack: %d %s", r.status, r.raw)
	}
	if after := entriesOf(t, h.as(sessA, http.MethodGet, "/v1/inbox", nil)); len(after) != 0 {
		t.Errorf("inbox after the ack = %v, want nothing", after)
	}
	lines := h.logs.lines(slog.LevelInfo, "inbox read")
	if len(lines) != 1 {
		t.Fatalf("inbox read lines = %d, want 1", len(lines))
	}
	attrs := map[string]string{}
	lines[0].Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.String()
		return true
	})
	if attrs["count"] != "2" || attrs["oldest_delay_ms"] != "120000" {
		t.Errorf("inbox read = %v, want count 2 and oldest_delay_ms 120000", attrs)
	}
	if r := h.as(sessA, http.MethodPost, "/v1/inbox/ack", map[string]any{"upto": page[1]["seq"]}); r.status != http.StatusOK {
		t.Errorf("a repeated ack: %d %s", r.status, r.raw)
	}
	if n := len(h.logs.lines(slog.LevelInfo, "inbox read")); n != 1 {
		t.Errorf("a repeated ack wrote an inbox read line")
	}
	if r := h.as(sessA, http.MethodGet, "/v1/inbox?limit=x", nil); r.status != http.StatusBadRequest {
		t.Errorf("limit=x: %d, want 400", r.status)
	}
}

func TestHistory_routeMapsEveryFilterAndMovesNothing(t *testing.T) {
	h := newHarness(t)
	h.mustRegisterAlone(sessA, "asker")
	h.mustRegisterAlone(sessB, "peer")
	h.mustRegisterAlone(sessC, "herald")
	h.mustPost(sessA, map[string]any{"agent": "peer"}, "question")
	h.clk.advance(time.Hour)
	h.mustPost(sessB, map[string]any{"agent": "asker"}, "answer")
	h.clk.advance(time.Minute)
	h.mustPost(sessC, map[string]any{"announce": true}, "notice")
	subjects := func(query string) []string {
		var out []string
		for _, e := range entriesOf(t, h.as(sessA, http.MethodGet, "/v1/history"+query, nil)) {
			out = append(out, fmt.Sprint(e["subject"]))
		}
		return out
	}
	since := "since=" + h.clk.now().Add(-30*time.Minute).Format(time.RFC3339)
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"", []string{"question", "answer", "notice"}},
		{"?with=@peer", []string{"question", "answer"}},
		{"?from=@me", []string{"question"}},
		{"?from=@peer", []string{"answer"}},
		{"?announce=1", []string{"notice"}},
		{"?grep=ANSW", []string{"answer"}},
		{"?" + since, []string{"answer", "notice"}},
		{"?until=" + testNow.Add(time.Minute).Format(time.RFC3339), []string{"question"}},
		{"?limit=1", []string{"notice"}},
		{"?with=peer&" + since, []string{"answer"}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			if got := subjects(tc.query); fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("history%s = %v, want %v", tc.query, got, tc.want)
			}
		})
	}
	if unread := entriesOf(t, h.as(sessA, http.MethodGet, "/v1/inbox", nil)); len(unread) != 2 {
		t.Errorf("inbox after history = %d entries, want both still unread", len(unread))
	}
	for _, q := range []string{"?since=soon", "?since=30m", "?thread=x", "?thread=0", "?limit=-1", "?full=yes", "?from=@me&with=nobody"} {
		if r := h.as(sessA, http.MethodGet, "/v1/history"+q, nil); r.status/100 != 4 {
			t.Errorf("history%s: %d, want a refusal", q, r.status)
		}
	}
}

func TestHistory_aWalkWithNoSinceKeepsTheWindowOfItsFirstPage(t *testing.T) {
	h := newHarness(t)
	for _, a := range []struct{ session, name string }{{sessA, "asker"}, {sessB, "peer"}} {
		if r := h.as(a.session, http.MethodPost, "/v1/register", registerBody(a.name, "24h", "/workspace/"+a.name)); r.status != http.StatusCreated {
			t.Fatalf("register %s: %d %s", a.name, r.status, r.raw)
		}
	}
	h.mustPost(sessB, map[string]any{"agent": "asker"}, "old")
	h.clk.advance(23*time.Hour + 50*time.Minute)
	if r := h.as(sessA, http.MethodPatch, "/v1/me", map[string]any{"ttl_ms": durMS("24h"), "where": where("a")}); r.status != http.StatusOK {
		t.Fatalf("renew asker: %d %s", r.status, r.raw)
	}
	h.mustPost(sessB, map[string]any{"agent": "asker"}, "new1")
	h.mustPost(sessB, map[string]any{"agent": "asker"}, "new2")
	first := h.as(sessA, http.MethodGet, "/v1/history?limit=2", nil)
	if items := entriesOf(t, first); len(items) != 2 || first.body["total"] != float64(3) {
		t.Fatalf("page 1 = %s, want new1 and new2 of 3", first.raw)
	}
	cursor, _ := first.body["next_cursor"].(string)
	h.clk.advance(20 * time.Minute)
	second := h.as(sessA, http.MethodGet, "/v1/history?limit=2&cursor="+cursor, nil)
	items := entriesOf(t, second)
	if len(items) != 1 || items[0]["subject"] != "old" || second.body["total"] != float64(3) {
		t.Errorf("page 2 = %s, want old and the total of page 1, 3", second.raw)
	}
}

// oldAndTwoNew gives asker a mailbox of "old", written 24 h 10 min ago and
// so outside the default window, and "new1" and "new2", written now.
func oldAndTwoNew(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	for _, a := range []struct{ session, name string }{{sessA, "asker"}, {sessB, "peer"}} {
		if r := h.as(a.session, http.MethodPost, "/v1/register", registerBody(a.name, "24h", "/workspace/"+a.name)); r.status != http.StatusCreated {
			t.Fatalf("register %s: %d %s", a.name, r.status, r.raw)
		}
	}
	h.mustPost(sessB, map[string]any{"agent": "asker"}, "old")
	h.clk.advance(23*time.Hour + 50*time.Minute)
	for _, s := range []string{sessA, sessB} {
		if r := h.as(s, http.MethodPatch, "/v1/me", map[string]any{"ttl_ms": durMS("24h"), "where": where("a")}); r.status != http.StatusOK {
			t.Fatalf("renew: %d %s", r.status, r.raw)
		}
	}
	h.clk.advance(20 * time.Minute)
	h.mustPost(sessB, map[string]any{"agent": "asker"}, "new1")
	h.mustPost(sessB, map[string]any{"agent": "asker"}, "new2")
	return h
}

func TestHistory_aWalkKeepsAnExplicitSinceAtAnyInstant(t *testing.T) {
	for _, tc := range []struct{ name, query string }{
		{"the Unix epoch", "since=1970-01-01T00:00:00Z"},
		{"before 1678", "since=1600-01-01T00:00:00Z"},
		{"year 1", "since=0001-01-01T00:00:00Z"},
		{"year 1 to year 9999", "since=0001-01-01T00:00:00Z&until=9999-12-31T23:59:59.999999999Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := oldAndTwoNew(t)
			first := h.as(sessA, http.MethodGet, "/v1/history?limit=2&"+tc.query, nil)
			if items := entriesOf(t, first); len(items) != 2 || first.body["total"] != float64(3) {
				t.Fatalf("page 1 = %s, want new1 and new2 of 3", first.raw)
			}
			cursor, _ := first.body["next_cursor"].(string)
			second := h.as(sessA, http.MethodGet, "/v1/history?limit=2&"+tc.query+"&cursor="+cursor, nil)
			items := entriesOf(t, second)
			if len(items) != 1 || items[0]["subject"] != "old" || second.body["total"] != float64(3) {
				t.Errorf("page 2 = %s, want old and the total of page 1, 3", second.raw)
			}
		})
	}
}

func TestHistory_aYearOneOrYear9999BoundIsAnInstant(t *testing.T) {
	h := oldAndTwoNew(t)
	for _, tc := range []struct {
		name, query string
		total       float64
	}{
		{"since year 9999 reads nothing", "since=9999-12-31T23:59:59Z", 0},
		{"until year 1 after since year 1 reads nothing", "since=0001-01-01T00:00:00Z&until=0001-01-01T00:00:00Z", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := h.as(sessA, http.MethodGet, "/v1/history?"+tc.query, nil)
			if items := entriesOf(t, r); len(items) != 0 || r.body["total"] != tc.total {
				t.Errorf("history?%s = %s, want no entries of %v", tc.query, r.raw, tc.total)
			}
		})
	}
	r := h.as(sessA, http.MethodGet, "/v1/history?until=0001-01-01T00:00:00Z", nil)
	if r.status != http.StatusBadRequest || r.str("code") != "invalid" {
		t.Errorf("until year 1 with no since = %d %s, want 400 invalid: the default window starts after it", r.status, r.raw)
	}
}

func TestHistory_lastReadIsTheLastAckedPage(t *testing.T) {
	h := newHarness(t)
	h.mustRegisterAlone(sessA, "asker")
	h.mustRegisterAlone(sessB, "peer")
	h.mustPost(sessB, map[string]any{"agent": "asker"}, "first")
	page := entriesOf(t, h.as(sessA, http.MethodGet, "/v1/inbox", nil))
	h.as(sessA, http.MethodPost, "/v1/inbox/ack", map[string]any{"upto": page[0]["seq"]})
	h.mustPost(sessB, map[string]any{"agent": "asker"}, "second")
	got := entriesOf(t, h.as(sessA, http.MethodGet, "/v1/history?last_read=1", nil))
	if len(got) != 1 || got[0]["subject"] != "first" {
		t.Errorf("last_read = %v, want the acked page alone", got)
	}
}

func TestThreads_listsLivePathThreadsUnderAPath(t *testing.T) {
	h := newHarness(t)
	h.mustRegister(sessA, "poster")
	h.mustPost(sessA, map[string]any{"path": repoGrelot + "/internal"}, "inner")
	h.mustPost(sessA, map[string]any{"path": "/workspace/other"}, "outer")
	paths := func(query string) []string {
		r := h.as(sessA, http.MethodGet, "/v1/threads"+query, nil)
		if r.status != http.StatusOK {
			t.Fatalf("threads%s: %d %s", query, r.status, r.raw)
		}
		var out []string
		for _, th := range r.body["items"].([]any) {
			out = append(out, th.(map[string]any)["path"].(string))
		}
		return out
	}
	if got := paths("?path=" + repoGrelot); fmt.Sprint(got) != "["+repoGrelot+"/internal]" {
		t.Errorf("threads under %s = %v", repoGrelot, got)
	}
	if got := paths(""); len(got) != 2 {
		t.Errorf("every thread = %v, want 2", got)
	}
	if r := h.as(sessA, http.MethodGet, "/v1/threads?path=/workspace/grelot/", nil); r.status != http.StatusBadRequest {
		t.Errorf("a non-canonical path: %d, want 400", r.status)
	}
	if r := h.as(sessB, http.MethodGet, "/v1/threads", nil); r.status != http.StatusGone {
		t.Errorf("a session with no identity: %d, want 410", r.status)
	}
}

func TestReceipts_routeForTheSenderAndRecipientsOnly(t *testing.T) {
	h := newHarness(t)
	h.mustRegisterAlone(sessA, "sender")
	h.mustRegisterAlone(sessB, "reader")
	h.mustRegisterAlone(sessC, "outsider")
	id := h.mustPost(sessA, map[string]any{"agent": "reader"}, "hello")
	path := fmt.Sprintf("/v1/messages/%d/receipts", int(id))
	state := func() string {
		r := h.as(sessA, http.MethodGet, path, nil)
		if r.status != http.StatusOK {
			t.Fatalf("receipts: %d %s", r.status, r.raw)
		}
		rs := r.body["recipients"].([]any)
		if len(rs) != 1 {
			t.Fatalf("recipients = %v, want the reader", rs)
		}
		e := rs[0].(map[string]any)
		return fmt.Sprint(e["name"], " ", e["state"], " ", e["read_at"] != nil)
	}
	if got := state(); got != "reader unread false" {
		t.Errorf("before the read: %s", got)
	}
	page := entriesOf(t, h.as(sessB, http.MethodGet, "/v1/inbox", nil))
	h.as(sessB, http.MethodPost, "/v1/inbox/ack", map[string]any{"upto": page[0]["seq"]})
	if got := state(); got != "reader read true" {
		t.Errorf("after the read: %s", got)
	}
	if r := h.as(sessC, http.MethodGet, path, nil); r.status != http.StatusForbidden {
		t.Errorf("an outsider: %d, want 403", r.status)
	}
	if r := h.as(sessA, http.MethodGet, "/v1/messages/x/receipts", nil); r.status != http.StatusBadRequest {
		t.Errorf("a bad id: %d, want 400", r.status)
	}
	if r := h.as(sessA, http.MethodGet, "/v1/messages/999/receipts", nil); r.status != http.StatusNotFound {
		t.Errorf("an unknown id: %d, want 404", r.status)
	}
}

func TestFollows_followAndUnfollowALiveThread(t *testing.T) {
	h := newHarness(t)
	h.mustRegister(sessA, "follower")
	h.mustRegister(sessB, "poster")
	h.mustPost(sessB, map[string]any{"path": "/workspace/other"}, "outer")
	h.mustPost(sessB, map[string]any{"path": repoGrelot}, "inner")
	follows := func(r *response) []any {
		if r.status != http.StatusOK {
			t.Fatalf("%d %s", r.status, r.raw)
		}
		return r.body["identity"].(map[string]any)["follows"].([]any)
	}
	if got := follows(h.as(sessA, http.MethodPut, "/v1/follows?path=/workspace/other", nil)); fmt.Sprint(got) != "[/workspace/other]" {
		t.Errorf("follows after follow = %v", got)
	}
	unfollowed := h.as(sessA, http.MethodDelete, "/v1/follows?path=/workspace/other", nil)
	if got := follows(unfollowed); len(got) != 0 {
		t.Errorf("follows after unfollow = %v", got)
	}
	if got := unfollowed.body["identity"].(map[string]any)["threaded"]; got != true {
		t.Errorf("threaded after a follow and its unfollow = %v, want true", got)
	}
	if r := h.as(sessA, http.MethodPut, "/v1/follows?path=/workspace/none", nil); r.status != http.StatusOK || !strings.Contains(fmt.Sprint(r.body["notices"]), "no thread lives at /workspace/none") {
		t.Errorf("follow with no thread: %d %s, want 200 saying no thread lives there", r.status, r.raw)
	}
	if r := h.as(sessA, http.MethodPut, "/v1/follows?path=/workspace/other", nil); r.status != http.StatusOK || fmt.Sprint(r.body["notices"]) != "[]" {
		t.Errorf("follow of a live thread: %d %s, want 200 with no notice", r.status, r.raw)
	}
	if got := fmt.Sprint(unfollowed.body["notices"]); got != "[]" {
		t.Errorf("unfollow of a plain follow: notices %s, want []", got)
	}
	if r := h.as(sessA, http.MethodPost, "/v1/reservations", map[string]any{"path": "/workspace/other", "reason": "editing", "ttl_ms": durMS("1h")}); r.status != http.StatusCreated {
		t.Fatalf("reserve: %d %s", r.status, r.raw)
	}
	if r := h.as(sessA, http.MethodDelete, "/v1/follows?path=/workspace/other", nil); r.status != http.StatusOK || !strings.Contains(fmt.Sprint(r.body["notices"]), "your reservation") {
		t.Errorf("unfollow under a held reservation: %d %s, want 200 naming the reservation that still delivers it", r.status, r.raw)
	}
	if r := h.as(sessA, http.MethodPut, "/v1/follows?path="+repoGrelot, nil); r.status != http.StatusOK || !strings.Contains(fmt.Sprint(r.body["notices"]), "your work path "+repoGrelot) {
		t.Errorf("follow of the work path: %d %s, want 200 saying the work path already reaches it", r.status, r.raw)
	}
	if r := h.as(sessA, http.MethodDelete, "/v1/follows?path="+repoGrelot, nil); r.status != http.StatusConflict {
		t.Errorf("unfollow under a work path: %d %s, want 409", r.status, r.raw)
	}
}
