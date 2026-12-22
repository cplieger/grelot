package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// identityRow is an identities row named name.
func identityRow(name string) string {
	return `{"id":2,"name":"` + name + `","description":"work","key_id":"k1","paths":["/workspace/a"],"tag":"0000000000000001.1","generation":1,"created":"2026-11-05T09:00:00Z"}`
}

// "no change" is a post declaration's word only: work project resolves it
// as the relative path it is, never sending it as written.
func TestWorkProjectResolvesEveryPath(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{"POST /api/projects": {status: http.StatusCreated, body: `{"id":1,"name":"p","paths":["/workspace/a"],"tag":"t"}`}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	t.Chdir(gitClone(t))
	code, _, errOut := a.run("work", "project", "p", "--paths", "no change")
	sent := rs.sent("POST /api/projects")
	if code != 0 || len(sent) != 1 {
		t.Fatalf("work project: exit %d, stderr %q, sent %+v; want one POST", code, errOut, sent)
	}
	if got := mustJSON(bodyOf(t, sent[0])["paths"]); got != `["/workspace/lib/no change"]` {
		t.Errorf("work project sent paths %s, want the clone's /workspace/lib/no change", got)
	}
}

// register sends identities.register, then renews the lease it names
// through me.update, and a 200 says the session's identity came back.
func TestRegister_sendsTheRowThenTheLease(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		want   string
	}{
		{"a new identity", http.StatusCreated, "grelot: you follow no thread yet"},
		{"the session's own", http.StatusOK, "already has the identity @ada, returned unchanged; its lease is renewed to the --ttl given"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rs := newRouteServer(t, map[string]routeAnswer{
				"POST /api/register":  {status: c.status, body: identityRow("ada")},
				"POST /api/me/update": {body: identityRow("ada")},
			})
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			code, out, errOut := a.run("register", "ada", "--paths", "/workspace/a", "--desc", "work", "--ttl=2h", "--take-over")
			if code != 0 {
				t.Fatalf("exit %d, stderr %q", code, errOut)
			}
			b := bodyOf(t, rs.sent("POST /api/register")[0])
			where, _ := b["where"].(map[string]any)
			delete(b, "where")
			if mustJSON(b) != `{"description":"work","name":"ada","paths":["/workspace/a"],"take_over":true}` || where["machine"] != testMachine {
				t.Errorf("register body %v, where %v", b, where)
			}
			if b := rs.sent("POST /api/me/update")[0].body; b != `{"ttl_ms":7200000}` {
				t.Errorf("lease body %s", b)
			}
			if !strings.Contains(out, c.want) || !strings.Contains(out, "@ada\n  description: work\n  paths: /workspace/a\n") {
				t.Errorf("stdout %q, want %q and the card", out, c.want)
			}
		})
	}
}

func TestRevive_sendsTheRowAndPrintsWhatCameBack(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{
		"POST /api/revive": {body: `{"identity":` + identityRow("cyd") + `,"unread":{"wake":2,"quiet":1},"moved":true}`},
	})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("revive", "cyd", "--ttl=1h")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	b := bodyOf(t, rs.sent("POST /api/revive")[0])
	where, _ := b["where"].(map[string]any)
	delete(b, "where")
	if mustJSON(b) != `{"name":"cyd","ttl_ms":3600000}` || where["machine"] != testMachine {
		t.Errorf("body %v, where %v", b, where)
	}
	for _, want := range []string{"grelot: @cyd moved to this session\n", "grelot: 3 unread: run grelot inbox\n", "@cyd\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout %q, want %q", out, want)
		}
	}
}

// grelot me in a shell no agent runs in names the server by its host and
// port only, since the URL's path can carry a gateway credential.
func TestMe_outsideASessionNamesOnlyTheServerHost(t *testing.T) {
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"identities":[]}`))
	}))
	t.Cleanup(srv.Close)
	pin, _ := testPins.Load(srv.URL)
	a := newAgent(t, &testServer{URL: srv.URL + "/sentinel-path-Zq9"}, "", pin.(string))
	delete(a.vars, "ALPHA_ID")
	code, out, errOut := a.run("me")
	want := "grelot: the server at " + strings.TrimPrefix(srv.URL, "https://") + " answers and accepts this token\n"
	if code != 0 || !strings.Contains(out, want) || strings.Contains(out+errOut, "sentinel") {
		t.Errorf("exit %d, stdout %q, stderr %q; want %q and no path", code, out, errOut, want)
	}
}

func TestMe_printsTheCardAndWhatItHolds(t *testing.T) {
	me := `{"state":"live","identity":` + identityRow("ada") + `,"lease_end":"2026-11-05T15:00:00Z","current":31,"wake":"watcher",` +
		`"reservations":[{"id":7,"path":"/workspace/a/x.go","reason":"r","holder":{"id":2,"name":"ada","registered":true},"expires":"2026-11-05T12:00:00Z"}],` +
		`"delegates":[{"id":6,"name":"ada/review","description":"reviewing","key_id":"k1","paths":[],"tag":"0000000000000001.1","generation":1,"created":"2026-11-05T09:00:00Z"}],` +
		`"links":[{"handle":"ada/spare","expires":"2026-11-05T10:00:00Z"}],"unread":{"wake":1,"quiet":2},"push":true}`
	rs := newRouteServer(t, map[string]routeAnswer{"GET /api/me": {body: me}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("me")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	for _, want := range []string{
		"lease until 2026-11-05 15:00 UTC", "unread: 3 (1 wake, 2 quiet)", "wake: watcher · host push: yes", "current task: T31",
		"reservation 7: /workspace/a/x.go, until 2026-11-05 12:00 UTC", "delegate @ada/review: reviewing", "unused link for @ada/spare",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout %q, want %q", out, want)
		}
	}
	rs = newRouteServer(t, map[string]routeAnswer{"GET /api/me": {body: `{"state":"none","wake":"","reservations":[],"delegates":[],"links":[],"unread":{"wake":0,"quiet":0},"push":false}`}})
	a = newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	if _, out, _ := a.run("me"); !strings.Contains(out, "no identity acts for this session") {
		t.Errorf("state none: stdout %q", out)
	}
}

func TestSetAndRenew_sendMePatch(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{"POST /api/me/update": {body: identityRow("ann")}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	if code, _, errOut := a.run("set", "--name", "ann", "--desc", "new work"); code != 0 {
		t.Fatalf("set: exit %d, stderr %q", code, errOut)
	}
	if code, out, errOut := a.run("renew", "--ttl=4h"); code != 0 || !strings.Contains(out, "grelot: @ann renewed for 4h") {
		t.Fatalf("renew: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	sent := rs.sent("POST /api/me/update")
	if len(sent) != 2 || sent[0].body != `{"name":"ann","description":"new work"}` || sent[1].body != `{"ttl_ms":14400000}` {
		t.Errorf("sent %+v", sent)
	}
	if code, _, _ := a.run("set"); code != exitUsage || len(rs.requests()) != 2 {
		t.Errorf("an empty set: exit %d, want a usage refusal sending nothing", code)
	}
}

// A held name's refusal prints its reason as the server words it.
func TestSet_aHeldNamePrintsTheRefusal(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{"POST /api/me/update": {
		status: http.StatusConflict,
		body:   `{"code":"name_held","message":"@bob is held by another identity: pick another name","remediation":"Pick another name; grelot who lists the names in use.","reason":"live","request_id":"r1"}`,
	}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, _, errOut := a.run("set", "--name", "bob")
	if code != exitFailed || !strings.Contains(errOut, "grelot: @bob is held by another identity: pick another name\ngrelot: a live identity holds that name\ngrelot: Pick another name") {
		t.Errorf("exit %d, stderr %q", code, errOut)
	}
}

// bye on identity_holds_work prints that nothing was retired, then each hold with
// the command that clears it, read from the caller's tasks and its me.
func TestBye_holdsWorkListsEachHoldWithItsCommand(t *testing.T) {
	me := `{"state":"live","identity":` + identityRow("ada") + `,"wake":"watcher",` +
		`"reservations":[{"id":7,"path":"/workspace/a/retry.go","reason":"r","holder":{"id":2,"name":"ada","registered":true},"expires":"2026-11-05T12:00:00Z"}],` +
		`"delegates":[{"id":6,"name":"ada/review","description":"","key_id":"k1","paths":[],"tag":"0000000000000001.1","generation":1,"created":"2026-11-05T09:00:00Z"}],` +
		`"links":[],"unread":{"wake":0,"quiet":0},"push":false}`
	rs := newRouteServer(t, map[string]routeAnswer{
		"DELETE /api/me": {status: http.StatusConflict, body: refusalWith("identity_holds_work", "this identity holds work", "Give or release your open tasks.", "")},
		"GET /api/tasks": {body: `{"items":[` + taskRow(31, "retry loops forever on 503", "") + `],"offset":0,"total":1}`},
		"GET /api/me":    {body: me},
	})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, _ := a.run("bye")
	if code != exitFailed {
		t.Errorf("exit %d, want %d", code, exitFailed)
	}
	if q := rs.sent("GET /api/tasks")[0].query; q != "mine=true&state=open" {
		t.Errorf("tasks query %q", q)
	}
	for _, want := range []string{
		"grelot: nothing was retired",
		`T31 "retry loops forever on 503": grelot work give T31 '@<name>' or grelot work release T31`,
		"reservation 7 /workspace/a/retry.go: grelot release 7",
		"@ada/review: grelot as ada/review work --mine", "grelot delegate revoke review ends it",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout %q, want %q", out, want)
		}
	}
	rs = newRouteServer(t, map[string]routeAnswer{"DELETE /api/me": {status: http.StatusNotFound, body: envelope("not_found", "no identity acts for this credential and session: run grelot register")}})
	a = newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	if code, out, _ := a.run("bye"); code != 0 || !strings.Contains(out, "already retired") {
		t.Errorf("a repeat: exit %d, stdout %q, want already retired", code, out)
	}
	// A 404 with no not_found code, as a proxy answers for a path it does
	// not route, retired nothing.
	rs = newRouteServer(t, map[string]routeAnswer{"DELETE /api/me": {status: http.StatusNotFound, body: "404 page not found"}})
	a = newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	if code, out, _ := a.run("bye"); code == 0 || strings.Contains(out, "already retired") {
		t.Errorf("a proxy's 404: exit %d, stdout %q, want a failure", code, out)
	}
}

func TestDelegateRevoke(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{"POST /api/delegates/review/revoke": {body: `{"ended":[{"id":7,"name":"ada/review","registered":false,"retired":"delegate_revoked"}],"link":true}`}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("delegate", "revoke", "review")
	if code != 0 || !strings.Contains(out, "the unused link review is revoked") || !strings.Contains(out, "@ada/review ended") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
}

// renew <id> and release <id> send the reservation's renew and release
// rows.
func TestReservationRenewAndRelease_sendTheirRows(t *testing.T) {
	const row = `{"id":5,"path":"/workspace/a","reason":"editing","holder":{"id":2,"name":"ada","registered":true},"expires":"2030-01-01T00:00:00Z"}`
	rs := newRouteServer(t, map[string]routeAnswer{
		"POST /api/reservations/5/renew":   {body: row},
		"POST /api/reservations/5/release": {status: http.StatusNoContent},
	})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	for _, args := range [][]string{{"renew", "5", "--ttl=30m"}, {"release", "5"}} {
		if code, out, errOut := a.run(args...); code != 0 {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
	if sent := rs.sent("POST /api/reservations/5/renew"); len(sent) != 1 || sent[0].body != `{"ttl_ms":1800000}` {
		t.Errorf("renew sent %v, want one with ttl_ms 1800000", sent)
	}
	if sent := rs.sent("POST /api/reservations/5/release"); len(sent) != 1 || sent[0].body != "" {
		t.Errorf("release sent %v, want one with no body", sent)
	}
}

// A plain http server URL with a key configured is refused before any
// request, loopback included, by a line that quotes no part of the URL,
// whose path can carry a gateway credential.
func TestCommands_refuseAPlainHTTPServer(t *testing.T) {
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { n.Add(1) }))
	t.Cleanup(srv.Close)
	a := newAgent(t, &testServer{URL: srv.URL + "/sentinel-path-Zq9"}, "s-1", "")
	for _, args := range [][]string{{"me"}, {"work", "take", "--next", "/workspace/a"}} {
		code, _, errOut := a.run(args...)
		if code != exitFailed || !strings.Contains(errOut, "is plain http, which would send this client's key in clear") || strings.Contains(errOut, "sentinel") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errOut)
		}
	}
	if code, out, _ := a.run("version"); code != 0 || !strings.Contains(out, "grelot server unknown: the server URL is plain http") || strings.Contains(out, "sentinel") {
		t.Errorf("version: exit %d, stdout %q", code, out)
	}
	if n.Load() != 0 {
		t.Errorf("the server took %d requests, want none", n.Load())
	}
}
