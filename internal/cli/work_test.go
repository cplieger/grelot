package cli

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// taskRow is a tasks row as the server answers it, T<id> titled title.
func taskRow(id int, title, extra string) string {
	return `{"id":` + strconv.Itoa(id) + `,"title":"` + title + `","state":"open","column":"available","path":"/workspace/lib",` +
		`"body":"","refs":[],"needs":[],"needed_by":[],"tag":"0000000000000001.1","needs_done":true,"current":false,` +
		`"created":"2030-01-01T00:00:00Z","updated":"2030-01-01T00:00:00Z"` + extra + `}`
}

// Each work subcommand sends its row with the body the row takes; a bare
// done or drop sends {}, since the row's body is required.
func TestWork_eachSubcommandSendsItsRow(t *testing.T) {
	row := taskRow(31, "retry", "")
	cases := []struct {
		name  string
		args  []string
		route string
		body  string
	}{
		{"take", []string{"take", "T31", "--start"}, "POST /api/v1/tasks/31/take", `{"start":true}`},
		{"give", []string{"give", "T31", "@bob"}, "POST /api/v1/tasks/31/give", `{"to":"bob"}`},
		{"release", []string{"release", "T31"}, "POST /api/v1/tasks/31/release", ``},
		{"start", []string{"start", "T31"}, "POST /api/v1/tasks/31/begin", ``},
		{"wait", []string{"wait", "T31"}, "POST /api/v1/tasks/31/wait", ``},
		{"link", []string{"link", "T31", "--needs", "T32"}, "POST /api/v1/tasks/31/link", `{"needs":32}`},
		{"unlink", []string{"unlink", "T31", "--needs", "T32"}, "POST /api/v1/tasks/31/unlink", `{"needs":32}`},
		{"bare done", []string{"done", "T31"}, "POST /api/v1/tasks/31/done", `{}`},
		{"drop with a note", []string{"drop", "T31", "--note", "superseded"}, "POST /api/v1/tasks/31/drop", `{"note":"superseded"}`},
		{"promote", []string{"open", "T31", "--own"}, "POST /api/v1/tasks/31/open", `{"own":true}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rs := newRouteServer(t, map[string]routeAnswer{c.route: {body: row}})
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			code, out, errOut := a.run(append([]string{"work"}, c.args...)...)
			if code != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
			}
			sent := rs.sent(c.route)
			if len(sent) != 1 || sent[0].body != c.body {
				t.Fatalf("sent %v, want one %s with body %q", sent, c.route, c.body)
			}
			if !strings.Contains(out, "T31 · available · retry · unowned") {
				t.Errorf("stdout %q, want the task's line", out)
			}
		})
	}
}

// --json prints the row each write answers, as the manual says of every
// work subcommand and of reserve; chain prints every row it read, the
// task first.
func TestWork_jsonPrintsTheServersRows(t *testing.T) {
	row := taskRow(31, "retry", "")
	routes := map[string]routeAnswer{
		"GET /api/v1/tasks/31":         {body: taskRow(31, "retry", `,"needs":[32]`)},
		"GET /api/v1/tasks/32":         {body: taskRow(32, "base", `,"needed_by":[31]`)},
		"POST /api/v1/tasks/31/update": {body: row},
		"POST /api/v1/reservations":    {status: http.StatusCreated, body: `{"id":5,"path":"/workspace/a","reason":"r","holder":{"id":2,"name":"ada","registered":true},"expires":"2030-01-01T00:00:00Z"}`},
	}
	for _, verb := range []string{"give", "release", "begin", "wait", "link", "unlink", "done", "drop"} {
		routes["POST /api/v1/tasks/31/"+verb] = routeAnswer{body: row}
	}
	rs := newRouteServer(t, routes)
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	for _, args := range [][]string{
		{"work", "give", "T31", "@bob", "--json"},
		{"work", "release", "T31", "--json"},
		{"work", "start", "T31", "--json"},
		{"work", "wait", "T31", "--json"},
		{"work", "link", "T31", "--needs", "T32", "--json"},
		{"work", "unlink", "T31", "--needs", "T32", "--json"},
		{"work", "done", "T31", "--json"},
		{"work", "drop", "T31", "--json"},
		{"work", "edit", "T31", "--revisit", "none", "--json"},
		{"reserve", "/workspace/a", "--ttl=30m", "--reason", "r", "--json"},
	} {
		code, out, errOut := a.run(args...)
		var got struct {
			ID int `json:"id"`
		}
		if err := json.Unmarshal([]byte(out), &got); code != 0 || err != nil || got.ID == 0 {
			t.Errorf("%v: exit %d, stdout %q, stderr %q, want the row as JSON", args, code, out, errOut)
		}
	}
	code, out, errOut := a.run("work", "chain", "T31", "--json")
	var chain []struct {
		ID int `json:"id"`
	}
	if err := json.Unmarshal([]byte(out), &chain); code != 0 || err != nil || len(chain) != 2 || chain[0].ID != 31 || chain[1].ID != 32 {
		t.Errorf("chain: exit %d, stdout %q, stderr %q, want T31's and T32's rows", code, out, errOut)
	}
}

// work edit --revisit sends only the revisit to tasks.update under
// If-Match, none as a clear of it. A 412 rereads the task once and resends
// under the new tag while the revisit still holds what was first read; one
// that moved prints the conflict and sends no second update.
func TestWork_editRevisitUpdatesOnlyTheRevisit(t *testing.T) {
	const update = "POST /api/v1/tasks/31/update"
	tagged := func(rev, extra string) string {
		return strings.Replace(taskRow(31, "idea", extra), `"tag":"0000000000000001.1"`, `"tag":"0000000000000001.`+rev+`"`, 1)
	}
	type step struct {
		reads   []string
		updates []routeAnswer
	}
	serve := func(t *testing.T, st *step) *routeServer {
		t.Helper()
		rs := &routeServer{}
		srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			rs.mu.Lock()
			defer rs.mu.Unlock()
			rs.got = append(rs.got, seen{header: r.Header.Clone(), method: r.Method, path: r.URL.Path, body: string(body)})
			w.Header().Set("Content-Type", "application/json")
			var a routeAnswer
			switch r.Method + " " + r.URL.Path {
			case "GET /api/v1/tasks/31":
				a, st.reads = routeAnswer{body: st.reads[0]}, st.reads[1:]
			case update:
				a, st.updates = st.updates[0], st.updates[1:]
			default:
				a = routeAnswer{status: http.StatusNotFound, body: envelope("not_found", "no route")}
			}
			w.WriteHeader(cmp.Or(a.status, http.StatusOK))
			_, _ = io.WriteString(w, a.body)
		}))
		t.Cleanup(srv.Close)
		rs.URL = srv.URL
		return rs
	}
	stale := routeAnswer{status: http.StatusPreconditionFailed, body: envelope("stale_version", "the task changed since it was read")}
	set := `,"state":"draft","revisit":"2027-01-11T00:00:00Z"`

	t.Run("none clears it", func(t *testing.T) {
		rs := serve(t, &step{reads: []string{tagged("1", set)}, updates: []routeAnswer{{body: tagged("2", `,"state":"draft"`)}}})
		a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
		if code, out, errOut := a.run("work", "edit", "T31", "--revisit", "none"); code != 0 {
			t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
		}
		sent := rs.sent(update)
		if len(sent) != 1 || sent[0].body != `{"clear":["revisit"]}` || sent[0].header.Get("If-Match") != `"0000000000000001.1"` {
			t.Errorf("sent %+v, want one update of {\"clear\":[\"revisit\"]} under the read tag", sent)
		}
	})
	t.Run("stale and unmoved resends once", func(t *testing.T) {
		rs := serve(t, &step{
			reads:   []string{tagged("1", set), tagged("2", set+`,"title":"renamed"`)},
			updates: []routeAnswer{stale, {body: tagged("3", `,"state":"draft"`)}},
		})
		a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
		if code, out, errOut := a.run("work", "edit", "T31", "--revisit", "none"); code != 0 {
			t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
		}
		sent := rs.sent(update)
		if len(sent) != 2 || sent[1].header.Get("If-Match") != `"0000000000000001.2"` || sent[1].body != `{"clear":["revisit"]}` {
			t.Errorf("sent %+v, want the update resent once under the reread tag", sent)
		}
	})
	t.Run("stale and moved prints the conflict", func(t *testing.T) {
		rs := serve(t, &step{
			reads:   []string{tagged("1", set), tagged("2", `,"state":"draft","revisit":"2027-02-01T00:00:00Z"`)},
			updates: []routeAnswer{stale},
		})
		a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
		code, out, errOut := a.run("work", "edit", "T31", "--revisit", "none")
		if code == 0 || len(rs.sent(update)) != 1 {
			t.Fatalf("exit %d, %d updates, stdout %q; want a failure after one update", code, len(rs.sent(update)), out)
		}
		for _, want := range []string{"revisit", "2027-02-01T00:00:00Z", "nothing was written", "grelot work edit T31 --revisit none"} {
			if !strings.Contains(errOut, want) {
				t.Errorf("stderr %q does not name %q", errOut, want)
			}
		}
	})
}

// open <path> and draft record a task with the title, the body on stdin,
// and the state, own and revisit each takes.
func TestWork_openAndDraftCreateTasks(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		want map[string]any
	}{
		{
			"open owned",
			[]string{"open", "/workspace/lib", "retry loops", "--own"},
			map[string]any{"path": "/workspace/lib", "title": "retry loops", "state": "open", "own": true, "body": "the body"},
		},
		{
			"draft",
			[]string{"draft", "/workspace/lib", "look again", "--revisit", "2027-01-11"},
			map[string]any{"path": "/workspace/lib", "title": "look again", "state": "draft", "revisit": "2027-01-11T00:00:00Z", "body": "the body"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			rs := newRouteServer(t, map[string]routeAnswer{"POST /api/v1/tasks": {status: http.StatusCreated, body: taskRow(40, "x", "")}})
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader("the body")
			code, _, errOut := a.run(append([]string{"work"}, c.args...)...)
			if code != 0 {
				t.Fatalf("exit %d, stderr %q", code, errOut)
			}
			sent := rs.sent("POST /api/v1/tasks")
			if len(sent) != 1 {
				t.Fatalf("sent %d creates, want 1", len(sent))
			}
			if got := bodyOf(t, sent[0]); mustJSON(got) != mustJSON(c.want) {
				t.Errorf("body %s, want %s", mustJSON(got), mustJSON(c.want))
			}
		})
	}
}

// take --next sends one tasks.takenext with the scope and start, and no
// Idempotency-Key.
func TestWork_takeNextIsSentOnce(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{"POST /api/v1/tasks/take-next": {body: taskRow(33, "next", "")}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("work", "take", "--next", "/workspace/lib", "--start")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	sent := rs.sent("POST /api/v1/tasks/take-next")
	if len(sent) != 1 {
		t.Fatalf("sent %v, want one take-next", sent)
	}
	if _, keyed := sent[0].header["Idempotency-Key"]; keyed {
		t.Errorf("take-next sent an Idempotency-Key")
	}
	if b := sent[0].body; b != `{"path":"/workspace/lib","start":true}` {
		t.Errorf("body %s", b)
	}
	if !strings.Contains(out, "grelot: T33 is yours") {
		t.Errorf("stdout %q", out)
	}
	code, _, errOut = a.run("work", "take", "--next")
	if code != exitUsage || !strings.Contains(errOut, "name the scope") {
		t.Errorf("an unscoped take --next: exit %d, stderr %q", code, errOut)
	}
}

// grelot work lists one compact line per task with the filters as the
// query, and --json prints the raw rows.
func TestWork_listSendsTheFiltersAndPrintsCompactLines(t *testing.T) {
	list := `{"items":[` + taskRow(1, "a", `,"owner":{"id":2,"name":"ada","registered":true},"current":true`) + `,` + taskRow(2, "b", "") + `],"offset":0,"total":2}`
	rs := newRouteServer(t, map[string]routeAnswer{"GET /api/v1/tasks": {body: list}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("work", "/workspace/lib", "--open", "--mine", "--in-progress")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	q := rs.sent("GET /api/v1/tasks")[0].query
	for _, want := range []string{"state=open", "mine=true", "in_progress=true", "path=%2Fworkspace%2Flib"} {
		if !strings.Contains(q, want) {
			t.Errorf("query %q, want %q", q, want)
		}
	}
	if !strings.Contains(out, "T1 · available (current) · a · @ada · ") || !strings.Contains(out, "T2 · available · b · unowned · ") {
		t.Errorf("stdout %q, want one line per task", out)
	}
	code, out, _ = a.run("work", "--json")
	var rows []map[string]any
	if code != 0 || json.Unmarshal([]byte(out[strings.Index(out, "["):]), &rows) != nil || len(rows) != 2 {
		t.Errorf("--json: exit %d, stdout %q, want the two raw rows", code, out)
	}
	code, _, errOut = a.run("work", "--state=bogus")
	if code != exitUsage || !strings.Contains(errOut, "is not open, draft, done, dropped or closed") {
		t.Errorf("a bad state: exit %d, stderr %q", code, errOut)
	}
}

// --blocking='@me' sends @me for the server to resolve, and a name without
// its @; each listed task prints, in the server's order, what it holds
// back and unblocks and one line per dependant.
func TestWork_blockingPrintsEachTasksDependants(t *testing.T) {
	ada := `{"id":2,"name":"ada","registered":true}`
	t1 := taskRow(1, "store", `,"owner":`+ada+`,"holds_back":3,"unblocks_count":2,"dependants":[`+
		`{"id":4,"title":"migrate","owner":null,"column":"waiting","unblocks":true},`+
		`{"id":5,"title":"ui","owner":{"id":3,"name":"bob","registered":true},"column":"waiting","unblocks":true}]`)
	t2 := taskRow(2, "api", `,"owner":`+ada+`,"holds_back":1,"unblocks_count":0,"dependants":[`+
		`{"id":7,"title":"docs","owner":null,"column":"waiting","unblocks":false}]`)
	list := `{"items":[` + t1 + `,` + t2 + `],"offset":0,"total":2}`
	rs := newRouteServer(t, map[string]routeAnswer{"GET /api/v1/tasks": {body: list}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("work", "--blocking=@me")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if q := rs.sent("GET /api/v1/tasks")[0].query; q != "blocking=%40me" {
		t.Errorf("query %q, want blocking=%%40me", q)
	}
	want := []string{
		"T1 · available · store · @ada · ",
		"  holds back 3 · unblocks 2\n" +
			"  needed by T4 · waiting · migrate · unowned · unblocks\n" +
			"  needed by T5 · waiting · ui · @bob · unblocks\n" +
			"T2 · available · api · @ada · ",
		"  holds back 1 · unblocks 0\n  needed by T7 · waiting · docs · unowned\n",
	}
	at := 0
	for _, w := range want {
		i := strings.Index(out[at:], w)
		if i < 0 {
			t.Fatalf("stdout %q, want %q after offset %d", out, w, at)
		}
		at += i + len(w)
	}
	if code, _, errOut := a.run("work", "--blocking=@ada"); code != 0 {
		t.Fatalf("--blocking=@ada: exit %d, stderr %q", code, errOut)
	}
	if q := rs.sent("GET /api/v1/tasks")[1].query; q != "blocking=ada" {
		t.Errorf("query %q, want blocking=ada", q)
	}
}

// taskPage is a history.list answer about a task: root is the task's row
// with polls as tasks.get answers it, items its comments, newest first.
func taskPage(row, polls string, items ...string) string {
	return `{"root":{"kind":"task","task":` + row[:len(row)-1] + `,"polls":[` + polls + `]}},"items":[` + strings.Join(items, ",") + `],"offset":0,"total":` + strconv.Itoa(len(items)) + `}`
}

// work show prints the record, its polls and its latest comments from one
// history read about the task, in about 20 lines however long the body.
func TestWork_showIsAboutTwentyLines(t *testing.T) {
	body := strings.Repeat("a line\\n", 40)
	row := taskRow(31, "retry", `,"needs":[32],"needed_by":[40],"note":"n","body":"`+body+`"`)
	row = strings.Replace(row, `"body":"",`, ``, 1)
	poll := `{"ref":{"kind":"poll","id":50},"question":"ship it?","state":"open","closes_at":"2030-01-02T14:00:00Z"}`
	comment := func(id int, subject string) string {
		return `{"at":"2030-01-01T09:00:00Z","wake":"none","about":{"kind":"task","id":31,"subject":"retry"},"thread":{"kind":"path","id":7,"path":"/workspace/lib"},` +
			`"ref":{"kind":"post","id":` + strconv.Itoa(id) + `},"sender":{"id":3,"name":"beta","registered":true},"subject":"` + subject + `","body":"x"}`
	}
	rs := newRouteServer(t, map[string]routeAnswer{"GET /api/v1/history": {body: taskPage(row, poll, comment(62, "newest"), comment(61, "older"))}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("work", "show", "T31")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if got := rs.requests(); len(got) != 1 || got[0].query != "about=task%3A31&limit=3" {
		t.Errorf("requests %+v, want one history read about task:31", got)
	}
	if n := strings.Count(out, "\n"); n > 22 {
		t.Errorf("show printed %d lines, want about 20: %q", n, out)
	}
	for _, want := range []string{"T31 · retry", "needs: T32 · needed by: T40", "| (32 more lines)", `poll: poll:50 "ship it?" · open until 2030-01-02 14:00 UTC`, "post:61 · @beta: older", "post:62 · @beta: newest"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout %q, want %q", out, want)
		}
	}
	if i, j := strings.Index(out, "post:61"), strings.Index(out, "post:62"); i < 0 || j < i {
		t.Errorf("stdout %q, want the newest comment last", out)
	}
}

// reserve --task names the task; a --task that is not T<n> is refused
// before anything is sent.
func TestReserve_namesItsTask(t *testing.T) {
	answer := `{"id":5,"path":"/workspace/a","task":31,"reason":"editing","holder":{"id":2,"name":"ada","registered":true},"expires":"2030-01-01T00:00:00Z"}`
	rs := newRouteServer(t, map[string]routeAnswer{"POST /api/v1/reservations": {status: http.StatusCreated, body: answer}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("reserve", "/workspace/a", "--ttl=30m", "--reason", "editing", "--task", "T31")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if b := rs.sent("POST /api/v1/reservations")[0].body; b != `{"task":31,"path":"/workspace/a","reason":"editing","ttl_ms":1800000}` {
		t.Errorf("body %s", b)
	}
	if !strings.Contains(out, "reservation 5 held on /workspace/a for T31 until") {
		t.Errorf("stdout %q", out)
	}
	for _, bad := range [][]string{{"--task", "31"}, {"--ttl=90s"}} {
		args := append([]string{"reserve", "/workspace/a", "--reason", "x", "--ttl=30m"}, bad...)
		before := len(rs.requests())
		if code, _, _ := a.run(args...); code != exitUsage || len(rs.requests()) != before {
			t.Errorf("%v: exit %d, want a usage refusal sending nothing", bad, code)
		}
	}
}

// reservations <path> and who --holds <path> read the reservations on
// the path, the caller's own included, then print each released row with
// its last holder's presence and the time since it was freed.
func TestReservations_aPathPrintsItsHoldersAndItsPreviousOnes(t *testing.T) {
	answer := `{"items":[{"id":5,"path":"/workspace/a/x.go","reason":"editing","holder":{"id":2,"name":"ada","registered":true},"expires":"2030-01-01T12:00:00Z"}],"offset":0,"total":1,` +
		`"released":[{"id":4,"path":"/workspace/a/retry.go","last_holder":{"id":3,"name":"bob","registered":true,"presence":"dormant","dormant_since":"2030-01-01T09:30:00Z"},"freed_since":"2030-01-01T10:00:00Z","freed_reason":"lease_ended"},` +
		`{"id":3,"path":"/workspace/a/old.go","last_holder":{"id":9,"name":"zed","registered":false,"presence":"retired"},"freed_since":"2030-01-01T11:00:00Z","freed_reason":"released"}]}`
	for _, args := range [][]string{{"reservations", "/workspace/a"}, {"who", "--holds", "/workspace/a"}} {
		rs := newRouteServer(t, map[string]routeAnswer{"GET /api/v1/reservations": {body: answer}})
		a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
		a.env.Now = func() time.Time { return time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC) }
		code, out, errOut := a.run(args...)
		if code != 0 {
			t.Fatalf("%v: exit %d, stderr %q", args, code, errOut)
		}
		if q := rs.sent("GET /api/v1/reservations")[0].query; q != "path=%2Fworkspace%2Fa" {
			t.Errorf("%v: query %q", args, q)
		}
		for _, want := range []string{
			"reservation 5 · /workspace/a/x.go · @ada",
			"/workspace/a/retry.go: free, last held by @bob (dormant since 2030-01-01 09:30 UTC), lease ended 2 h ago",
			"/workspace/a/old.go: free, last held by @zed (no longer registered), released 1 h ago",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%v: stdout %q, want %q", args, out, want)
			}
		}
	}
}

// work show names an unowned task's previous owner with its presence.
func TestWork_showNamesThePreviousOwner(t *testing.T) {
	row := taskRow(31, "retry", `,"last_owner":{"id":3,"name":"bob","registered":true,"presence":"live"},"unowned_since":"2030-01-01T10:00:00Z","unowned_reason":"released"`)
	rs := newRouteServer(t, map[string]routeAnswer{"GET /api/v1/history": {body: taskPage(row, "")}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Now = func() time.Time { return time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC) }
	code, out, errOut := a.run("work", "show", "T31")
	if want := "  owner: unowned, last owned by @bob (live), released 2 h ago\n"; code != 0 || !strings.Contains(out, want) {
		t.Errorf("exit %d, stdout %q, stderr %q, want %q", code, out, errOut, want)
	}
}

// follow --wake sends subscriptions.follow and unfollow subscriptions.delete
// for a path, a task or a thread.
func TestFollow_sendsTheSubscription(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{"POST /api/v1/subscriptions/follow": {status: http.StatusNoContent}, "DELETE /api/v1/subscriptions": {status: http.StatusNoContent}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	for _, c := range []struct {
		args        []string
		route, body string
		query       string
	}{
		{[]string{"follow", "/workspace/lib", "--wake=tasks"}, "POST /api/v1/subscriptions/follow", `{"target":{"path":"/workspace/lib","kind":"path"},"level":"tasks"}`, ""},
		{[]string{"follow", "/workspace/lib"}, "POST /api/v1/subscriptions/follow", `{"target":{"path":"/workspace/lib","kind":"path"},"level":"mentions"}`, ""},
		{[]string{"follow", "--thread", "9", "--wake=all"}, "POST /api/v1/subscriptions/follow", `{"target":{"id":9,"kind":"thread"},"level":"all"}`, ""},
		{[]string{"follow", "post:10552"}, "POST /api/v1/subscriptions/follow", `{"target":{"id":10552,"kind":"post"}}`, ""},
		{[]string{"work", "follow", "T31"}, "POST /api/v1/subscriptions/follow", `{"target":{"id":31,"kind":"task"}}`, ""},
		{[]string{"unfollow", "/workspace/lib"}, "DELETE /api/v1/subscriptions", ``, "kind=path&path=%2Fworkspace%2Flib"},
		{[]string{"unfollow", "post:10552"}, "DELETE /api/v1/subscriptions", ``, "id=10552&kind=post"},
		{[]string{"work", "unfollow", "T31"}, "DELETE /api/v1/subscriptions", ``, "id=31&kind=task"},
	} {
		before := len(rs.sent(c.route))
		if code, _, errOut := a.run(c.args...); code != 0 {
			t.Fatalf("%v: exit %d, stderr %q", c.args, code, errOut)
		}
		sent := rs.sent(c.route)
		if len(sent) != before+1 {
			t.Fatalf("%v: no %s sent", c.args, c.route)
		}
		if s := sent[len(sent)-1]; !sameJSON(s.body, c.body) || s.query != c.query {
			t.Errorf("%v: body %q query %q, want %q %q", c.args, s.body, s.query, c.body, c.query)
		}
	}
	if code, _, errOut := a.run("follow", "/workspace/lib", "--wake=loud"); code != exitUsage || !strings.Contains(errOut, "is not a level") {
		t.Errorf("a bad level: exit %d, stderr %q", code, errOut)
	}
	if code, _, errOut := a.run("follow", "post:10552", "--wake=all"); code != exitUsage || !strings.Contains(errOut, "takes no --wake") {
		t.Errorf("a post follow with a level: exit %d, stderr %q", code, errOut)
	}
}

// sameJSON reports whether a and b are the same JSON value, or both empty.
func sameJSON(a, b string) bool {
	if a == "" || b == "" {
		return a == b
	}
	var x, y any
	return json.Unmarshal([]byte(a), &x) == nil && json.Unmarshal([]byte(b), &y) == nil && reflect.DeepEqual(x, y)
}

// A follow of a post whose root is a task prints the task follow its
// refusal's detail names; one in a thread that takes no comments names
// the thread follow.
func TestFollow_aRootRefusalPrintsTheFittingFollow(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{
			name: "root_kind_mismatch", status: http.StatusBadRequest, want: "Follow the task with grelot work follow T31",
			body: `{"code":"root_kind_mismatch","message":"the id's root is another kind","remediation":"r","request_id":"r1","detail":{"root":{"kind":"task","id":31}}}`,
		},
		{
			name: "root_elsewhere", status: http.StatusBadRequest, want: "grelot follow --thread <id> follows its thread",
			body: `{"code":"root_elsewhere","message":"the root takes no comments","remediation":"r","request_id":"r1"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rs := newRouteServer(t, map[string]routeAnswer{"POST /api/v1/subscriptions/follow": {status: tc.status, body: tc.body}})
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			if code, _, errOut := a.run("follow", "post:10552"); code == 0 || !strings.Contains(errOut, tc.want) {
				t.Errorf("exit %d, stderr %q, want a line naming %q", code, errOut, tc.want)
			}
		})
	}
}

// A list read past its first page sends the next page's cursor as the
// page query parameter httpwire's list rows take.
func TestWork_listReadsEveryPage(t *testing.T) {
	var n int
	rs := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		n++
		if r.URL.Query().Get("cursor") == "" {
			_, _ = w.Write([]byte(`{"items":[` + taskRow(1, "a", "") + `],"next_cursor":"c2","offset":0,"total":2}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[` + taskRow(2, "b", "") + `],"prev_cursor":"c1","offset":1,"total":2}`))
	}))
	t.Cleanup(rs.Close)
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("work")
	if code != 0 || n != 2 || !strings.Contains(out, "T1 ·") || !strings.Contains(out, "T2 ·") {
		t.Errorf("exit %d, %d requests, stdout %q, stderr %q; want both pages", code, n, out, errOut)
	}
}

// work edit sends one tasks.update for every field it names: a title, a
// body from stdin or cleared with --body=none, and a revisit date or none;
// work revisit is gone.
func TestWork_editSendsOneUpdate(t *testing.T) {
	for _, c := range []struct {
		name, task, stdin, want string
		args                    []string
	}{
		{name: "the body cleared", task: "31", args: []string{"--body=none"}, want: `{"clear":["body"]}`},
		{name: "the revisit cleared", task: "88", args: []string{"--revisit", "none"}, want: `{"clear":["revisit"]}`},
		{name: "a revisit date", task: "88", args: []string{"--revisit", "2027-01-11"}, want: `{"revisit":"2027-01-11T00:00:00Z"}`},
		{name: "a title and a new body", task: "31", args: []string{"--title", "retry loops", "--body"}, stdin: "the new body", want: `{"title":"retry loops","body":"the new body"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			id, _ := strconv.Atoi(c.task)
			rs := newRouteServer(t, map[string]routeAnswer{
				"GET /api/v1/tasks/" + c.task:              {body: taskRow(id, "x", "")},
				"POST /api/v1/tasks/" + c.task + "/update": {body: taskRow(id, "x", "")},
			})
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader(c.stdin)
			if code, out, errOut := a.run(append([]string{"work", "edit", "T" + c.task}, c.args...)...); code != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
			}
			sent := rs.sent("POST /api/v1/tasks/" + c.task + "/update")
			if len(sent) != 1 || sent[0].body != c.want {
				t.Errorf("sent %+v, want one update of %s", sent, c.want)
			}
		})
	}
	for _, c := range []struct {
		name, want string
		args       []string
	}{
		{name: "nothing to edit", args: []string{"work", "edit", "T31"}, want: "name what changes"},
		{name: "a body value", args: []string{"work", "edit", "T31", "--body=x"}, want: "--body=none"},
		{name: "work revisit", args: []string{"work", "revisit", "T31", "none"}, want: "revisit is no subcommand"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rs := newRouteServer(t, map[string]routeAnswer{})
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			if code, _, errOut := a.run(c.args...); code != exitUsage || !strings.Contains(errOut, c.want) {
				t.Errorf("exit %d, stderr %q, want a usage refusal naming %q", code, errOut, c.want)
			}
			if n := len(rs.requests()); n != 0 {
				t.Errorf("%d requests sent, want none", n)
			}
		})
	}
}

// A task write prints the opening post it wrote, and a secret-shaped field
// with the edit that replaces or clears it.
func TestWork_writePrintsTheOpeningPostAndTheSecret(t *testing.T) {
	for _, c := range []struct {
		name, extra, want, absent string
	}{
		{name: "opened", extra: `,"opened":{"kind":"post","id":812}`, want: "grelot: its opening post is post:812\n"},
		{
			name: "a secret body", extra: `,"secret_warning":{"rule":"github-pat","field":"body"}`,
			want: "grelot: T40's body looks like it holds a secret (github-pat): rotate the secret first, since every reader keeps what it read, then run grelot work edit T40 --body=none\n",
		},
		{name: "a secret title", extra: `,"secret_warning":{"rule":"github-pat","field":"title"}`, want: "then run grelot work edit T40 --title <title>\n"},
		{name: "neither", absent: "grelot: its opening post"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rs := newRouteServer(t, map[string]routeAnswer{"POST /api/v1/tasks": {status: http.StatusCreated, body: taskRow(40, "x", c.extra)}})
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader("the body")
			code, out, errOut := a.run("work", "open", "/workspace/lib", "retry loops")
			if code != 0 || !strings.Contains(out, c.want) {
				t.Errorf("exit %d, stdout %q, stderr %q, want %q", code, out, errOut, c.want)
			}
			if c.absent != "" && strings.Contains(out, c.absent) {
				t.Errorf("stdout %q carries %q", out, c.absent)
			}
		})
	}
}
