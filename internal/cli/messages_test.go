package cli

import (
	"net/http"
	"strings"
	"testing"
)

// inbox prints the removal notices, then the messages, then acks through
// the last message's reference.
func TestInbox_printsNoticesAndMessagesThenAcks(t *testing.T) {
	page := `{"messages":[` + messageRow(7, "first") + `,` + messageRow(8, `line one\nline two`) + `],` +
		`"notices":[{"ref":{"kind":"post","id":3},"at":"2026-11-05T08:00:00Z","kind":"retracted","by":{"id":3,"name":"beta","registered":true},"thread":3}]}`
	rs := newRouteServer(t, map[string]routeAnswer{"GET /v1/inbox": {body: page}, "POST /v1/inbox/ack": {status: http.StatusNoContent}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("inbox")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	for _, want := range []string{
		"grelot: post:3 in thread 3, which you read, was retracted by @beta at 2026-11-05 08:00 UTC\n",
		"post:7 · thread 3 direct with @ada · from @beta · 2026-11-05 09:00 UTC" + dataLabel + "\n  subject: s\n  | first\n",
		"  | line one\n  | line two\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout %q, want %q", out, want)
		}
	}
	if acks := rs.sent("POST /v1/inbox/ack"); len(acks) != 1 || acks[0].body != `{"through":{"kind":"post","id":8}}` {
		t.Errorf("acks %+v, want one through post:8", acks)
	}
}

// A refused ack prints the server's reason and asks for a fresh page.
func TestInbox_aRefusedAckPrintsTheReason(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{
		"GET /v1/inbox":      {body: `{"messages":[` + messageRow(7, "x") + `],"notices":[]}`},
		"POST /v1/inbox/ack": {status: http.StatusConflict, body: envelope("page_identity", "this page was read as another identity")},
	})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, _, errOut := a.run("inbox")
	if code != exitFailed || !strings.Contains(errOut, "this page was read as another identity") || !strings.Contains(errOut, "Read a fresh page to see what remains: run grelot inbox") {
		t.Errorf("exit %d, stderr %q", code, errOut)
	}
}

// history prints the newest page oldest first, first lines unless --full,
// and a tombstone for a removed message; --path keeps the path's threads.
func TestHistory(t *testing.T) {
	removed := `{"at":"2026-11-05T09:30:00Z","wake":"none","thread":{"kind":"path","id":4,"path":"/workspace/a"},"ref":{"kind":"post","id":9},` +
		`"sender":{"id":3,"name":"beta","registered":true},"removed":{"at":"2026-11-05T09:40:00Z","kind":"deleted","by":{"id":1,"name":"user","registered":true}}}`
	other := strings.Replace(messageRow(5, "elsewhere"), `"kind":"direct","id":3,"direct":{"id":2,"name":"ada","registered":true}`, `"kind":"path","id":6,"path":"/workspace/b"`, 1)
	page := `{"items":[` + removed + `,` + messageRow(8, `one\ntwo`) + `,` + other + `],"offset":0,"total":3}`
	rs := newRouteServer(t, map[string]routeAnswer{"GET /v1/history": {body: page}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("history", "--thread", "4")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if q := rs.sent("GET /v1/history")[0].query; q != "limit=20&thread=4" {
		t.Errorf("query %q", q)
	}
	if !strings.Contains(out, "  | one\n  (first line only: add --full for the whole body)\n") || strings.Contains(out, "two") {
		t.Errorf("stdout %q, want the first line only", out)
	}
	if !strings.Contains(out, "post:9 · thread 4 /workspace/a · from @beta · 2026-11-05 09:30 UTC · deleted by @user at 2026-11-05 09:40 UTC\n") {
		t.Errorf("stdout %q, want the tombstone", out)
	}
	if i, j := strings.Index(out, "post:5"), strings.Index(out, "post:9"); i < 0 || j < i {
		t.Errorf("stdout %q, want the newest last", out)
	}
	_, out, _ = a.run("history", "--path", "/workspace/a")
	if !strings.Contains(out, "post:9") || strings.Contains(out, "post:5") || strings.Contains(out, "post:8") {
		t.Errorf("--path stdout %q, want only /workspace/a's thread", out)
	}
}

// receipts names a message by post:<id> or announcement:<id> and refuses a
// bare number naming both forms.
func TestReceipts(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{"GET /v1/announcements/4/receipts": {body: `{"receipts":[` +
		`{"who":{"id":2,"name":"ada","registered":true},"read":"2026-11-05T10:00:00Z","woken":true},{"who":{"id":3,"name":"bob","registered":false},"woken":false}]}`}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("receipts", "announcement:4")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	for _, want := range []string{"@ada · read at 2026-11-05 10:00 UTC · woken", "@bob (no longer registered) · unread", "grelot: 1 of 2 have read announcement:4"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout %q, want %q", out, want)
		}
	}
	code, _, errOut = a.run("receipts", "4")
	if code != exitUsage || !strings.Contains(errOut, "write post:<id> or announcement:<id>") {
		t.Errorf("a bare number: exit %d, stderr %q", code, errOut)
	}
}

func TestThreads_listsTheConversations(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{"GET /v1/conversations": {body: `{"items":[{"thread":{"kind":"task","id":9,"task":31},"last":` +
		strings.Replace(messageRow(7, "x"), `"kind":"direct","id":3,"direct":{"id":2,"name":"ada","registered":true}`, `"kind":"task","id":9,"task":31`, 1) + `,"unread":2}],"offset":0,"total":1}`}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("threads")
	if code != 0 || !strings.Contains(out, "thread 9 T31 · 2 unread · last post:7 from @beta at 2026-11-05 09:00 UTC") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
}

// wait holds on events.wait and reads the inbox once it rings.
func TestWait_readsTheInboxOnceItRings(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{
		"POST /v1/events/wait": {body: `{"rung":true}`},
		"GET /v1/inbox":        {body: `{"messages":[` + messageRow(7, "reply") + `],"notices":[]}`},
		"POST /v1/inbox/ack":   {status: http.StatusNoContent},
	})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("wait", "--timeout=10m")
	if code != 0 || !strings.Contains(out, "  | reply\n") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if b := rs.sent("POST /v1/events/wait")[0].body; b != `{"wait_ms":55000}` {
		t.Errorf("wait body %s", b)
	}
}

// retract within the hour prints the tombstone and the rotate advice;
// after it the refusal; a bare number is refused naming both forms
// (MSG-R3).
func TestRetract(t *testing.T) {
	tomb := `{"at":"2026-11-05T09:00:00Z","wake":"none","thread":{"kind":"path","id":4,"path":"/workspace/a"},"ref":{"kind":"announcement","id":7},` +
		`"sender":{"id":2,"name":"ada","registered":true},"removed":{"at":"2026-11-05T09:20:00Z","kind":"retracted","by":{"id":2,"name":"ada","registered":true}}}`
	rs := newRouteServer(t, map[string]routeAnswer{
		"POST /v1/announcements/7/retract": {body: tomb},
		"POST /v1/posts/8/retract":         {status: http.StatusConflict, body: refusalWith("retract_window_closed", "post:8 was posted over an hour ago", "A message is retracted within 1 hour of posting; ask the owner to delete it.", "")},
	})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("retract", "announcement:7")
	if code != 0 || !strings.Contains(out, "announcement:7 · thread 4 /workspace/a · from @ada · 2026-11-05 09:00 UTC · retracted by @ada at 2026-11-05 09:20 UTC\n") ||
		!strings.Contains(out, "rotate a leaked secret first") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if len(rs.sent("POST /v1/posts/7/retract")) != 0 {
		t.Error("retract announcement:7 reached the post")
	}
	if code, _, errOut := a.run("retract", "post:8"); code != exitFailed || !strings.Contains(errOut, "ask the owner to delete it") {
		t.Errorf("a closed window: exit %d, stderr %q", code, errOut)
	}
	before := len(rs.requests())
	if code, _, errOut := a.run("retract", "7"); code != exitUsage || !strings.Contains(errOut, "post:<id> or announcement:<id>") || len(rs.requests()) != before {
		t.Errorf("a bare number: exit %d, stderr %q, want refused before sending", code, errOut)
	}
}

// A direct post to a name of no agent prints the server's line naming
// grelot who; a held name prints who holds it (ID-4).
func TestIdentityLines_fromTheRefusals(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{
		"POST /v1/posts": {status: http.StatusNotFound, body: envelope("not_found", "@nobody is not an agent: grelot who lists every agent")},
		"POST /v1/register": {status: http.StatusConflict, body: `{"code":"name_held","message":"@cyd is held by another identity: pick another name",` +
			`"remediation":"Pick another name; grelot who lists the names in use.","reason":"dormant","request_id":"r1"}`},
	})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("hi")
	if _, _, errOut := a.run(append([]string{"post", "@nobody", "s"}, keep...)...); !strings.Contains(errOut, "grelot: @nobody is not an agent: grelot who lists every agent\n") {
		t.Errorf("stderr %q", errOut)
	}
	if _, _, errOut := a.run("register", "cyd", "--paths", "/workspace/a", "--desc", "d"); !strings.Contains(errOut, "grelot: a dormant identity holds that name, for 3 days after its lease ended\n") {
		t.Errorf("stderr %q", errOut)
	}
}
