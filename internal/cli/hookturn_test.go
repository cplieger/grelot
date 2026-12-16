package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/v2/internal/client"
)

// hookTurnFile is alpha with every turn and lifecycle role. Its stop
// block is JSON, its stop notice a systemMessage, and its session
// end acts only for a deleted chat.
const hookTurnFile = hookAlphaFile + `  prompt:
    event: Prompt
    stdin: {agent_id: agent_id}
    outputs:
      context: {text: "{{.Context}}"}
  stop:
    event: Stop
    stdin: {agent_id: agent_id}
    outputs:
      block: {text: '{"decision":"block","reason":{{json .Reason}}}'}
      notice: {text: '{"systemMessage":{{json .Reason}}}'}
  turn_end: {event: TurnEnd, stdin: {agent_id: agent_id}}
  session_end: {event: End, stdin: {agent_id: agent_id}, when: {reason: [delete]}}
  subagent_stop: {event: SubStop, stdin: {agent_id: agent_id}}
`

const blockPrefix = `{"decision":"block","reason":`

// prompt runs the prompt hook of session s-1 with text as the prompt.
func (a *agent) prompt(text string) (code int, stdout string) {
	in, _ := json.Marshal(map[string]string{"session_id": "s-1", "prompt": text})
	code, stdout = a.hook("prompt", string(in))
	return code, stdout
}

// blockReason is the reason of a JSON block line, "" when out is none.
func blockReason(t *testing.T, out string) string {
	t.Helper()
	if !strings.HasPrefix(out, blockPrefix) {
		return ""
	}
	var b struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(out), &b); err != nil {
		t.Fatalf("block %q is not JSON: %v", out, err)
	}
	return b.Reason
}

// liveMe is GET /api/me's answer for a live toolbelt-dev with unread its
// UnreadCounts.
func liveMe(unread string) string {
	return `{"state":"live","identity":{"id":2,"name":"toolbelt-dev","description":"","key_id":"k1","paths":[],"tag":"0000000000000001.1",` +
		`"generation":1,"created":"2026-11-05T09:00:00Z"},"wake":"watcher","reservations":[],"delegates":[],"links":[],"unread":` + unread + `,"push":false}`
}

// meServer answers GET /api/me with a live identity's row, POST
// /api/lifecycle/report with its event, and keeps every request.
func meServer(t *testing.T, unread string) *routeServer {
	t.Helper()
	return newRouteServer(t, map[string]routeAnswer{
		"GET /api/me":                {body: liveMe(unread)},
		"POST /api/lifecycle/report": {body: `{"event":"turn_start"}`},
	})
}

// The prompt hook opens its turn with lifecycle.report turn_start, then
// reads GET /api/me, which changes nothing, and prints the turn's line.
func TestHookPrompt_opensTheTurnThenReadsMe(t *testing.T) {
	rs := meServer(t, `{"wake":1,"quiet":1}`)
	a := hooked(t, newAgent(t, &testServer{URL: rs.URL}, "s-1", ""), "alpha", hookTurnFile)
	code, out := a.prompt("x")
	if code != 0 || !strings.HasPrefix(out, "grelot: @toolbelt-dev · 2 unread") {
		t.Errorf("exit %d, stdout %q; want the turn's line", code, out)
	}
	got := rs.requests()
	if len(got) != 2 || got[0].method+" "+got[0].path != "POST /api/lifecycle/report" || got[0].body != `{"event":"turn_start"}` ||
		got[1].method+" "+got[1].path != "GET /api/me" || got[1].query != "" {
		t.Errorf("requests %+v, want turn_start then a plain GET /api/me", got)
	}
}

// The turn's line names how long ago the identity last acked a page, and
// says nothing of it before the first ack.
func TestHookPrompt_namesTheLastRead(t *testing.T) {
	read := newRouteServer(t, map[string]routeAnswer{
		"GET /api/me":                {body: strings.Replace(liveMe(`{"wake":0,"quiet":2}`), `"push":false}`, `"push":false,"last_read":"2026-11-05T09:25:00Z"}`, 1)},
		"POST /api/lifecycle/report": {body: `{"event":"turn_start"}`},
	})
	a := hooked(t, newAgent(t, &testServer{URL: read.URL}, "s-1", ""), "alpha", hookTurnFile)
	a.env.Now = func() time.Time { return time.Date(2026, 11, 5, 9, 30, 0, 0, time.UTC) }
	if _, out := a.prompt("x"); !strings.HasPrefix(out, "grelot: @toolbelt-dev · 2 unread · last read 5 min ago · desc set 30 min ago") {
		t.Errorf("stdout %q, want the last read after the unread count", out)
	}
	never := meServer(t, `{"wake":0,"quiet":2}`)
	a = hooked(t, newAgent(t, &testServer{URL: never.URL}, "s-1", ""), "alpha", hookTurnFile)
	a.env.Now = func() time.Time { return time.Date(2026, 11, 5, 9, 30, 0, 0, time.UTC) }
	if _, out := a.prompt("x"); !strings.HasPrefix(out, "grelot: @toolbelt-dev · 2 unread · desc set 30 min ago") {
		t.Errorf("stdout %q, want no last read before the first ack", out)
	}
}

// A first prompt prints no reminder before the description is an hour
// old, and one once it is.
func TestHookPrompt_remindsOfAnOldDescription(t *testing.T) {
	rs := meServer(t, `{"wake":0,"quiet":0}`)
	a := hooked(t, newAgent(t, &testServer{URL: rs.URL}, "s-1", ""), "alpha", hookTurnFile)
	a.env.Now = func() time.Time { return time.Date(2026, 11, 5, 9, 30, 0, 0, time.UTC) }
	if _, out := a.prompt("x"); strings.Contains(out, "still true?") {
		t.Errorf("stdout %q, want no reminder at 30 minutes", out)
	}
	a.env.Now = func() time.Time { return time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC) }
	if _, out := a.prompt("x"); !strings.Contains(out, "still true? `grelot set --desc` if not") {
		t.Errorf("stdout %q, want the reminder", out)
	}
}

// A fault the hook cannot get past, a client config it cannot read, a 2xx
// answer that is not JSON or a plain http server URL, fails open like an
// outage: one line, and nothing held. The line gives a fixed reason and
// quotes no error text, since it reaches the agent and a server URL's path
// or a config value can carry a credential: an answer that is not JSON and
// a plain http URL are named as such, and a config fault sends the agent
// to grelot me.
func TestHook_failsOpenOnAFaultItCannotRead(t *testing.T) {
	garbled := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "<html>sign in to the proxy</html>")
	}))
	t.Cleanup(garbled.Close)
	roles := []struct {
		role   string
		notice bool
	}{
		{role: "session_start"},
		{role: "prompt"},
		{role: "stop", notice: true},
	}
	for _, r := range roles {
		t.Run(r.role, func(t *testing.T) {
			check := func(t *testing.T, a *agent, names string, absent ...string) {
				t.Helper()
				code, out := a.hook(r.role, `{"session_id":"s-1","prompt":"x"}`)
				line := strings.TrimSuffix(out, "\n")
				if r.notice {
					var n struct {
						SystemMessage string `json:"systemMessage"`
					}
					if err := json.Unmarshal([]byte(line), &n); err != nil {
						t.Fatalf("stdout %q, want the line as the notice", out)
					}
					line = n.SystemMessage
				}
				if code != 0 || strings.Count(out, "\n") != 1 || !strings.HasPrefix(line, "grelot: could not check this session's identity (") ||
					!strings.HasSuffix(line, "); nothing is held") || !strings.Contains(line, names) || strings.Contains(line, "cannot be reached") {
					t.Errorf("exit %d, stdout %q; want 0 and one could-not-check line naming %q", code, out, names)
				}
				for _, s := range absent {
					if strings.Contains(line, s) {
						t.Errorf("line %q quotes %q", line, s)
					}
				}
			}
			t.Run("no client config", func(t *testing.T) {
				a := hooked(t, newAgent(t, &testServer{URL: garbled.URL}, "s-1", ""), "alpha", hookTurnFile)
				file := client.ConfigFile(a.env.ConfigDir)
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				check(t, a, "run grelot me for the reason", file)
			})
			t.Run("a 2xx that is not JSON", func(t *testing.T) {
				a := hooked(t, newAgent(t, &testServer{URL: garbled.URL}, "s-1", ""), "alpha", hookTurnFile)
				check(t, a, "the server's answer is not the JSON this client reads: check that the client and server versions match with grelot version", "/api/")
			})
			t.Run("a plain http server URL", func(t *testing.T) {
				a := hooked(t, newAgent(t, &testServer{URL: "http://g.example/sentinel-path-Zq9"}, "s-1", ""), "alpha", hookTurnFile)
				check(t, a, "the server URL is plain http", "sentinel-path-Zq9", "g.example")
			})
		})
	}
}

func TestHookSessionEnd_givesUpAtItsBudget(t *testing.T) {
	slow := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	t.Cleanup(slow.Close)
	file := strings.Replace(hookTurnFile, "session_end: {event: End,", "session_end: {event: End, budget: 200ms,", 1)
	a := hooked(t, newAgent(t, &testServer{URL: slow.URL}, "s-1", ""), "alpha", file)
	start := time.Now()
	code, out := a.hook("session_end", `{"session_id":"s-1","reason":"delete"}`)
	if d := time.Since(start); code != 0 || out != "" || d > 2*time.Second {
		t.Errorf("exit %d, stdout %q after %s; want 0 and nothing within the 200ms budget", code, out, d)
	}
}

// The stop hook sends one events.hold and holds the turn when it says
// block; a 404 there reads GET /api/me and asks a session with no identity
// to register, once.
func TestHookStop_holdsOnTheHoldsAnswer(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{
		"POST /api/events/hold":      {body: `{"wake":"watcher","counts":{"wake":2,"quiet":1},"block":true,"down":false}`},
		"POST /api/lifecycle/report": {body: `{"event":"turn_end"}`},
	})
	a := hooked(t, newAgent(t, &testServer{URL: rs.URL}, "s-1", ""), "alpha", hookTurnFile)
	code, out := a.hook("stop", `{"session_id":"s-1"}`)
	if code != 0 || !strings.Contains(blockReason(t, out), "unread 3 (2 wake, 1 quiet); run grelot inbox before you stop") {
		t.Errorf("exit %d, stdout %q; want the hold", code, out)
	}
	if b := rs.sent("POST /api/events/hold")[0].body; b != `{"for":"stop"}` {
		t.Errorf("hold body %s", b)
	}
	none := newRouteServer(t, map[string]routeAnswer{
		"POST /api/events/hold": {status: http.StatusNotFound, body: envelope("not_found", "no identity acts for this credential and session: run grelot register")},
		"GET /api/me":           {body: `{"state":"none","wake":"","reservations":[],"delegates":[],"links":[],"unread":{"wake":0,"quiet":0},"push":false}`},
	})
	a = hooked(t, newAgent(t, &testServer{URL: none.URL}, "s-1", ""), "alpha", hookTurnFile)
	if _, out := a.hook("stop", `{"session_id":"s-1"}`); !strings.Contains(blockReason(t, out), "not registered. Register now if you can") {
		t.Errorf("stdout %q, want the register hold", out)
	}
	if _, out := a.hook("stop", `{"session_id":"s-1"}`); out != "" {
		t.Errorf("a second stop printed %q, want nothing: it asks once", out)
	}
}

// The turn-end, session-end and subagent-stop hooks each send their
// lifecycle event and print nothing.
func TestHookLifecycle_sendsEachEvent(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{"POST /api/lifecycle/report": {body: `{"event":"turn_end"}`}})
	a := hooked(t, newAgent(t, &testServer{URL: rs.URL}, "s-1", ""), "alpha", hookTurnFile)
	for _, c := range []struct{ role, stdin string }{
		{"turn_end", `{"session_id":"s-1"}`},
		{"session_end", `{"session_id":"s-1","reason":"delete"}`},
		{"subagent_stop", `{"session_id":"s-sub","agent_id":"a-1"}`},
	} {
		if code, out := a.hook(c.role, c.stdin); code != 0 || out != "" {
			t.Errorf("%s: exit %d, stdout %q", c.role, code, out)
		}
	}
	var bodies []string
	for _, s := range rs.sent("POST /api/lifecycle/report") {
		bodies = append(bodies, s.body)
	}
	want := []string{`{"event":"turn_end"}`, `{"event":"session_end"}`, `{"agent_id":"a-1","event":"subagent_stop"}`}
	if strings.Join(bodies, " ") != strings.Join(want, " ") {
		t.Errorf("bodies %v, want %v", bodies, want)
	}
}

// An ack refused for its token records no refused ack, so a newer server's
// stop hook still holds the turn for the unread messages instead of saying
// this client cannot ack them.
func TestHookStop_aRefusedTokenLeavesTheHoldAsItWas(t *testing.T) {
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Grelot-Version", "v2.1.0")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/inbox":
			_, _ = io.WriteString(w, inboxPage([]string{messageRow(7, "x")}, nil, "tok-1"))
		case "POST /api/inbox/ack":
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, envelope("inbox_token_invalid", "this inbox page's token does not open for this credential and identity"))
		case "POST /api/events/hold":
			_, _ = io.WriteString(w, `{"wake":"watcher","counts":{"wake":1,"quiet":0},"block":true,"down":false}`)
		default:
			_, _ = io.WriteString(w, `{"event":"turn_end"}`)
		}
	}))
	t.Cleanup(srv.Close)
	a := hooked(t, newAgent(t, &testServer{URL: srv.URL}, "s-1", ""), "alpha", hookTurnFile)
	if code, _, errOut := a.run("inbox"); code != exitFailed || !strings.Contains(errOut, "token does not open") {
		t.Fatalf("inbox: exit %d, stderr %q, want the refused ack", code, errOut)
	}
	if _, out := a.hook("stop", `{"session_id":"s-1"}`); !strings.Contains(blockReason(t, out), "unread 1 (1 wake, 0 quiet); run grelot inbox before you stop") {
		t.Errorf("stdout %q, want the hold on the unread message", out)
	}
}
