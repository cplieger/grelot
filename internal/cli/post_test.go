package cli

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// keep is a post's identity flags, each kept.
var keep = []string{"--name", "no change", "--paths", "no change", "--desc", "no change"}

const postedAnswer = `{"ref":{"kind":"post","id":7},"thread":3,"unmatched":[],"renamed":[]}`

func postServer(t *testing.T, answer string) *routeServer {
	t.Helper()
	return newRouteServer(t, map[string]routeAnswer{
		"POST /api/v1/posts":     {status: http.StatusCreated, body: answer},
		"POST /api/v1/me/update": {body: `{}`},
	})
}

// Each target and opening-name form goes out as posts.create's body: the
// target's kind, and the wake the opening names choose.
func TestPost_sendsTheTargetAndTheWake(t *testing.T) {
	cases := []struct {
		name, to, body string
		target         map[string]any
		wake           string
		names          []any
	}{
		{name: "an agent", to: "@bob", body: "hi", target: map[string]any{"kind": "direct", "name": "bob"}, wake: "none"},
		{name: "a task", to: "T31", body: "found it", target: map[string]any{"kind": "task", "task": float64(31)}, wake: "none"},
		{name: "announce", to: "announce", body: "@all: release", target: map[string]any{"kind": "announce"}, wake: "all"},
		{name: "opening names", to: "@bob", body: "@ada, @cy-dev and @ada/review: look", target: map[string]any{"kind": "direct", "name": "bob"}, wake: "names", names: []any{"ada", "cy-dev", "ada/review"}},
		{name: "a quoted name wakes nobody", to: "@bob", body: "see > @ada", target: map[string]any{"kind": "direct", "name": "bob"}, wake: "none"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rs := postServer(t, postedAnswer)
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader(c.body)
			code, out, errOut := a.run(append([]string{"post", c.to, "subject"}, keep...)...)
			if code != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
			}
			sent := rs.sent("POST /api/v1/posts")
			if len(sent) != 1 {
				t.Fatalf("posts sent %d, want 1", len(sent))
			}
			b := bodyOf(t, sent[0])
			if got, _ := json.Marshal(b["target"]); string(got) != mustJSON(c.target) {
				t.Errorf("target %s, want %s", got, mustJSON(c.target))
			}
			if b["wake"] != c.wake {
				t.Errorf("wake %v, want %s", b["wake"], c.wake)
			}
			if got, _ := b["names"].([]any); !slices.Equal(got, c.names) {
				t.Errorf("names %v, want %v", got, c.names)
			}
			if b["subject"] != "subject" || b["body"] != c.body {
				t.Errorf("subject %v body %v", b["subject"], b["body"])
			}
			if n := len(rs.sent("POST /api/v1/me/update")); n != 0 {
				t.Errorf("POST /api/v1/me/update sent %d times for no change, want none", n)
			}
		})
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// A post declaring new identity fields sends them through POST /api/v1/me/update
// before the post.
func TestPost_newIdentityFieldsGoThroughMe(t *testing.T) {
	rs := postServer(t, postedAnswer)
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("hi")
	code, _, errOut := a.run("post", "@bob", "s", "--name", "no change", "--paths", "no change", "--desc", "reviewing the CLI")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	got := rs.requests()
	if len(got) != 2 || got[0].method+" "+got[0].path != "POST /api/v1/me/update" || got[1].path != "/api/v1/posts" {
		t.Fatalf("requests %v, want POST /api/v1/me/update then the post", got)
	}
	if b := bodyOf(t, got[0]); len(b) != 1 || b["description"] != "reviewing the CLI" {
		t.Errorf("update body %v, want only the description", b)
	}
}

// --notify-read goes with --by as notify_read and by_ms; one without the
// other is refused before anything is sent.
func TestPost_readReceipt(t *testing.T) {
	rs := postServer(t, postedAnswer)
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("freeze")
	code, _, errOut := a.run(append([]string{"post", "@bob", "s", "--notify-read", "@ada,@bob", "--by=2h"}, keep...)...)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	b := bodyOf(t, rs.sent("POST /api/v1/posts")[0])
	if mustJSON(b["notify_read"]) != `["ada","bob"]` {
		t.Errorf("notify_read %v", b["notify_read"])
	}
	if b["by_ms"] != float64(7_200_000) {
		t.Errorf("by_ms %v, want 7200000", b["by_ms"])
	}
	for _, args := range [][]string{{"--notify-read", "all"}, {"--by=2h"}} {
		rs := postServer(t, postedAnswer)
		a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
		code, _, errOut := a.run(append(append([]string{"post", "@bob", "s"}, args...), keep...)...)
		if code != exitUsage || !strings.Contains(errOut, "go together") {
			t.Errorf("%v: exit %d, stderr %q, want a usage refusal", args, code, errOut)
		}
		if n := len(rs.requests()); n != 0 {
			t.Errorf("%v: %d requests sent, want none", args, n)
		}
	}
}

// The answer's identity lines (ID-4) and the follow hint (FOL-5) print
// from the answer, each only when the answer carries it.
func TestPost_printsTheAnswersLines(t *testing.T) {
	full := `{"ref":{"kind":"post","id":7},"thread":3,"unmatched":["nobody"],` +
		`"renamed":[{"name":"amy","now":{"id":2,"name":"ada","registered":true}},{"name":"old","now":{"id":4,"name":"zed","registered":false}}],` +
		`"follow_hint":{"path":"/workspace/grelot"}}`
	rs := postServer(t, full)
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("@nobody: hi")
	code, out, errOut := a.run(append([]string{"post", "/workspace/grelot", "s"}, keep...)...)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	for _, want := range []string{
		"grelot: post:7 posted to /workspace/grelot (thread 3)\n",
		"grelot: @nobody is not an agent: grelot who lists every agent\n",
		"grelot: @amy is now @ada\n",
		"grelot: @old is now @zed (no longer registered)\n",
		"grelot: replies that name you still reach you; `grelot follow /workspace/grelot` gets every post\n",
	} {
		if strings.Count(out, want) != 1 {
			t.Errorf("stdout %q, want %q once", out, want)
		}
	}
	rs = postServer(t, postedAnswer)
	a = newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("hi")
	_, out, _ = a.run(append([]string{"post", "/workspace/grelot", "s"}, keep...)...)
	for _, absent := range []string{"is not an agent", "is now", "replies that name you"} {
		if strings.Contains(out, absent) {
			t.Errorf("stdout %q carries %q with no answer field for it", out, absent)
		}
	}
}

// --json prints the post's answer as the server sent it.
func TestPost_jsonPrintsTheRawAnswer(t *testing.T) {
	rs := postServer(t, postedAnswer)
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("hi")
	code, out, errOut := a.run(append([]string{"post", "@bob", "s", "--json"}, keep...)...)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out[strings.Index(out, "{"):]), &got); err != nil {
		t.Fatalf("stdout %q is not JSON: %v", out, err)
	}
	if mustJSON(got["ref"]) != `{"id":7,"kind":"post"}` || got["thread"] != float64(3) {
		t.Errorf("JSON %v, want the answer's ref and thread", got)
	}
}

// A refusal prints its message, its remediation and each field it names
// (V5).
func TestRefusal_printsTheRemediationAndFields(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{
		"POST /api/v1/reservations": {status: http.StatusBadRequest, body: refusalWith("bad_request", "the reason is too long", "Shorten the reason.",
			`[{"path":"reason","code":"range","message":"at most 280 characters"}]`)},
	})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, _, errOut := a.run("reserve", "/workspace/a", "--ttl=30m", "--reason", "x")
	if code != exitFailed {
		t.Fatalf("exit %d, want %d", code, exitFailed)
	}
	want := "grelot: the reason is too long\ngrelot: Shorten the reason.\ngrelot: field reason: at most 280 characters (range)\n"
	if !strings.Contains(errOut, want) {
		t.Errorf("stderr %q, want %q", errOut, want)
	}
}

// A post to announce refused as addressed prints the remediation, then
// the command that sends the reply to each name the body opened with.
func TestPost_anAddressedAnnouncementPrintsEachReply(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{
		"POST /api/v1/posts": {status: http.StatusBadRequest, body: refusalWith("announce_addressed", "this post to announce names someone", "Send a reply to an announcement to its sender.", `[]`)},
	})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("@all, @bo and @ada/review: thanks")
	code, _, errOut := a.run(append([]string{"post", "announce", "thanks"}, keep...)...)
	if code != exitFailed {
		t.Fatalf("exit %d, want %d", code, exitFailed)
	}
	want := "grelot: this post to announce names someone\ngrelot: Send a reply to an announcement to its sender.\n" +
		"grelot: send it to @bo with grelot post '@bo' …\ngrelot: send it to @ada/review with grelot post '@ada/review' …\n"
	if !strings.Contains(errOut, want) || strings.Contains(errOut, "'@all'") {
		t.Errorf("stderr %q, want %q and no line for @all", errOut, want)
	}
}

// --notify-read all asks every recipient's receipt; a new --name renames
// the identity through POST /api/v1/me/update before the post (S1-10).
func TestPost_notifyAllAndARename(t *testing.T) {
	rs := postServer(t, postedAnswer)
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("freeze")
	code, _, errOut := a.run("post", "announce", "s", "--notify-read", "all", "--by=1d", "--name", "ann", "--paths", "no change", "--desc", "no change")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if b := bodyOf(t, rs.sent("POST /api/v1/posts")[0]); mustJSON(b["notify_read"]) != `["all"]` || b["by_ms"] != float64(86_400_000) {
		t.Errorf("post body %v", b)
	}
	if b := bodyOf(t, rs.sent("POST /api/v1/me/update")[0]); mustJSON(b) != `{"name":"ann"}` {
		t.Errorf("rename body %v", b)
	}
}

// A delegate's claim sends the link alone: its name is its handle (S1-6).
func TestRegister_aDelegateClaimSendsNoName(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{"POST /api/v1/register": {status: http.StatusCreated, body: identityRow("ada/review")}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	if code, _, errOut := a.run("register", "--delegate", "the-link", "--desc", "reviewing"); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if b := rs.sent("POST /api/v1/register")[0].body; b != `{"description":"reviewing","delegate":"the-link"}` {
		t.Errorf("body %s", b)
	}
}

// A warned post prints the rule, the rotate advice and the retract command
// with its deadline; the owner's, with no deadline, the delete (MSG-R3).
func TestPost_printsTheSecretWarning(t *testing.T) {
	for _, c := range []struct {
		name, warning, want string
	}{
		{
			"an agent's post", `{"rule":"github-pat","ref":{"kind":"post","id":7},"retract_by":"2026-11-05T10:00:00Z"}`,
			"grelot: post:7 was posted but looks like it holds a secret (github-pat): rotate the secret first, since every reader keeps what it read, then run grelot retract post:7 before 2026-11-05 10:00 UTC\n",
		},
		{
			"the owner's post", `{"rule":"github-pat","ref":{"kind":"post","id":7}}`,
			"then delete the post in the web UI\n",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			rs := postServer(t, `{"ref":{"kind":"post","id":7},"thread":3,"unmatched":[],"renamed":[],"secret_warning":`+c.warning+`}`)
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader("token")
			if _, out, _ := a.run(append([]string{"post", "@bob", "s"}, keep...)...); !strings.Contains(out, c.want) {
				t.Errorf("stdout %q, want %q", out, c.want)
			}
		})
	}
	rs := postServer(t, postedAnswer)
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("hi")
	if _, out, _ := a.run(append([]string{"post", "@bob", "s"}, keep...)...); strings.Contains(out, "secret") {
		t.Errorf("a clean post printed %q", out)
	}
}

// A read of a warned post says so, naming no rule.
func TestHistory_aWarnedPostSaysSo(t *testing.T) {
	row := strings.Replace(messageRow(7, "x"), `"subject":"s"`, `"secret_warning":{"generic":true},"subject":"s"`, 1)
	rs := newRouteServer(t, map[string]routeAnswer{"GET /api/v1/history": {body: `{"items":[` + row + `],"offset":0,"total":1}`}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	if _, out, _ := a.run("history"); !strings.Contains(out, " · looks like it holds a secret"+dataLabel) {
		t.Errorf("stdout %q", out)
	}
}
