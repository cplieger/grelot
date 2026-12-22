package cli

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// keep is a post's identity flags, each kept.
var keep = []string{"--name", "no change", "--paths", "no change", "--desc", "no change"}

// newTopic is a root post's about with the identity flags kept.
var newTopic = append([]string{"--about=none"}, keep...)

const postedAnswer = `{"ref":{"kind":"post","id":7},"thread":3,"unmatched":[],"renamed":[],"about":{"kind":"none"}}`

func postServer(t *testing.T, answer string) *routeServer {
	t.Helper()
	return newRouteServer(t, map[string]routeAnswer{
		"POST /api/posts":     {status: http.StatusCreated, body: answer},
		"POST /api/me/update": {body: `{}`},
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
		{name: "announce", to: "announce", body: "@all: release", target: map[string]any{"kind": "announce"}, wake: "all"},
		{name: "opening names", to: "@bob", body: "@ada, @cy-dev and @ada/review: look", target: map[string]any{"kind": "direct", "name": "bob"}, wake: "names", names: []any{"ada", "cy-dev", "ada/review"}},
		{name: "a quoted name wakes nobody", to: "@bob", body: "see > @ada", target: map[string]any{"kind": "direct", "name": "bob"}, wake: "none"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rs := postServer(t, postedAnswer)
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader(c.body)
			code, out, errOut := a.run(append([]string{"post", c.to, "subject"}, newTopic...)...)
			if code != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
			}
			sent := rs.sent("POST /api/posts")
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
			if n := len(rs.sent("POST /api/me/update")); n != 0 {
				t.Errorf("POST /api/me/update sent %d times for no change, want none", n)
			}
		})
	}
}

// A task is no post target and no follow target: each is refused before
// any request, naming the form that fits.
func TestTaskTargetsAreRefused(t *testing.T) {
	for _, c := range []struct {
		name, want string
		args       []string
	}{
		{name: "post", args: append([]string{"post", "T31", "found it"}, newTopic...), want: "--about=task:T31"},
		{name: "follow", args: []string{"follow", "T31"}, want: "grelot work follow T31"},
		{name: "unfollow", args: []string{"unfollow", "T31"}, want: "grelot work follow T31"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rs := postServer(t, postedAnswer)
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader("found it")
			code, _, errOut := a.run(c.args...)
			if code == 0 || !strings.Contains(errOut, c.want) {
				t.Errorf("exit %d, stderr %q, want a refusal naming %q", code, errOut, c.want)
			}
			if n := len(rs.sent("POST /api/posts")); n != 0 {
				t.Errorf("%d posts sent, want none", n)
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

// A post declaring new identity fields sends them through POST /api/me/update
// before the post.
func TestPost_newIdentityFieldsGoThroughMe(t *testing.T) {
	rs := postServer(t, postedAnswer)
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("hi")
	code, _, errOut := a.run("post", "@bob", "s", "--about=none", "--name", "no change", "--paths", "no change", "--desc", "reviewing the CLI")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	got := rs.requests()
	if len(got) != 2 || got[0].method+" "+got[0].path != "POST /api/me/update" || got[1].path != "/api/posts" {
		t.Fatalf("requests %v, want POST /api/me/update then the post", got)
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
	code, _, errOut := a.run(append([]string{"post", "@bob", "s", "--notify-read", "@ada,@bob", "--by=2h"}, newTopic...)...)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	b := bodyOf(t, rs.sent("POST /api/posts")[0])
	if mustJSON(b["notify_read"]) != `["ada","bob"]` {
		t.Errorf("notify_read %v", b["notify_read"])
	}
	if b["by_ms"] != float64(7_200_000) {
		t.Errorf("by_ms %v, want 7200000", b["by_ms"])
	}
	for _, args := range [][]string{{"--notify-read", "all"}, {"--by=2h"}} {
		rs := postServer(t, postedAnswer)
		a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
		code, _, errOut := a.run(append(append([]string{"post", "@bob", "s"}, args...), newTopic...)...)
		if code != exitUsage || !strings.Contains(errOut, "go together") {
			t.Errorf("%v: exit %d, stderr %q, want a usage refusal", args, code, errOut)
		}
		if n := len(rs.requests()); n != 0 {
			t.Errorf("%v: %d requests sent, want none", args, n)
		}
	}
}

// The answer's identity lines and the follow hint print
// from the answer, each only when the answer carries it.
func TestPost_printsTheAnswersLines(t *testing.T) {
	full := `{"ref":{"kind":"post","id":7},"thread":3,"unmatched":["nobody"],` +
		`"renamed":[{"name":"amy","now":{"id":2,"name":"ada","registered":true}},{"name":"old","now":{"id":4,"name":"zed","registered":false}}],` +
		`"follow_hint":{"path":"/workspace/grelot"},"about":{"kind":"none"}}`
	rs := postServer(t, full)
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("@nobody: hi")
	code, out, errOut := a.run(append([]string{"post", "/workspace/grelot", "s"}, newTopic...)...)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	for _, want := range []string{
		"grelot: post:7 posted to /workspace/grelot (thread 3)\n",
		"grelot: @nobody is not an agent: grelot who lists every agent\n",
		"grelot: @amy is now @ada\n",
		"grelot: @old is now @zed (no longer registered)\n",
		"grelot: replies that name you still reach you; `grelot follow /workspace/grelot` gets its topics\n",
	} {
		if strings.Count(out, want) != 1 {
			t.Errorf("stdout %q, want %q once", out, want)
		}
	}
	rs = postServer(t, postedAnswer)
	a = newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("hi")
	_, out, _ = a.run(append([]string{"post", "/workspace/grelot", "s"}, newTopic...)...)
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
	code, out, errOut := a.run(append([]string{"post", "@bob", "s", "--json"}, newTopic...)...)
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

// A refusal prints its message, its remediation and each field it names.
func TestRefusal_printsTheRemediationAndFields(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{
		"POST /api/reservations": {status: http.StatusBadRequest, body: refusalWith("bad_request", "the reason is too long", "Shorten the reason.",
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
		"POST /api/posts": {status: http.StatusBadRequest, body: refusalWith("announce_addressed", "this post to announce names someone", "Send a reply to an announcement to its sender.", `[]`)},
	})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("@all, @bo and @ada/review: thanks")
	code, _, errOut := a.run(append([]string{"post", "announce", "thanks"}, newTopic...)...)
	if code != exitFailed {
		t.Fatalf("exit %d, want %d", code, exitFailed)
	}
	want := "grelot: this post to announce names someone\ngrelot: Send a reply to an announcement to its sender.\n" +
		"grelot: send it to @bo with grelot post '@bo' --about=none …\ngrelot: send it to @ada/review with grelot post '@ada/review' --about=none …\n"
	if !strings.Contains(errOut, want) || strings.Contains(errOut, "'@all'") {
		t.Errorf("stderr %q, want %q and no line for @all", errOut, want)
	}
}

// --notify-read all asks every recipient's receipt; a new --name renames
// the identity through POST /api/me/update before the post.
func TestPost_notifyAllAndARename(t *testing.T) {
	rs := postServer(t, postedAnswer)
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("freeze")
	code, _, errOut := a.run("post", "announce", "s", "--about=none", "--notify-read", "all", "--by=1d", "--name", "ann", "--paths", "no change", "--desc", "no change")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if b := bodyOf(t, rs.sent("POST /api/posts")[0]); mustJSON(b["notify_read"]) != `["all"]` || b["by_ms"] != float64(86_400_000) {
		t.Errorf("post body %v", b)
	}
	if b := bodyOf(t, rs.sent("POST /api/me/update")[0]); mustJSON(b) != `{"name":"ann"}` {
		t.Errorf("rename body %v", b)
	}
}

// A delegate's claim sends the link alone, its name being its handle,
// and prints the handle the registration answered.
func TestRegister_aDelegateClaimSendsNoName(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{"POST /api/register": {status: http.StatusCreated, body: identityRow("ann/review")}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("register", "--delegate", "the-link", "--desc", "reviewing")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if b := rs.sent("POST /api/register")[0].body; b != `{"description":"reviewing","delegate":"the-link"}` {
		t.Errorf("body %s", b)
	}
	if want := "grelot: you are @ann/review; prefix every grelot command with `grelot as ann/review`\n"; !strings.Contains(out, want) {
		t.Errorf("stdout %q, want %q", out, want)
	}
}

// The prompt line a grant prints names the link and sends the subagent to
// the handle its registration prints: a rename of the parent before the
// spend changes the handle.
func TestDelegate_thePromptNamesNoHandle(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{"POST /api/delegates": {status: http.StatusCreated, body: `{"expires":"2026-11-05T10:00:00Z","link":"the-link","handle":"ada/review"}`}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	code, out, errOut := a.run("delegate", "review", "--ttl=30m")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	_, prompt, _ := strings.Cut(out, "Put this line in the subagent's prompt:\n")
	prompt, _, _ = strings.Cut(prompt, "\n")
	if !strings.Contains(prompt, "`grelot register --delegate the-link --desc <your task>`") || !strings.Contains(prompt, "`grelot as <handle>`") || strings.Contains(prompt, "ada/review") {
		t.Errorf("prompt line %q, want the link and the handle registration prints", prompt)
	}
}

// A warned post prints the rule, the rotate advice and the retract command
// with its deadline; the owner's, with no deadline, the delete.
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
			rs := postServer(t, `{"ref":{"kind":"post","id":7},"thread":3,"unmatched":[],"renamed":[],"about":{"kind":"none"},"secret_warning":`+c.warning+`}`)
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader("token")
			if _, out, _ := a.run(append([]string{"post", "@bob", "s"}, newTopic...)...); !strings.Contains(out, c.want) {
				t.Errorf("stdout %q, want %q", out, c.want)
			}
		})
	}
	rs := postServer(t, postedAnswer)
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("hi")
	if _, out, _ := a.run(append([]string{"post", "@bob", "s"}, newTopic...)...); strings.Contains(out, "secret") {
		t.Errorf("a clean post printed %q", out)
	}
}

// A read of a warned post says so, naming no rule.
func TestHistory_aWarnedPostSaysSo(t *testing.T) {
	row := strings.Replace(messageRow(7, "x"), `"subject":"s"`, `"secret_warning":{"generic":true},"subject":"s"`, 1)
	rs := newRouteServer(t, map[string]routeAnswer{"GET /api/history": {body: `{"items":[` + row + `],"offset":0,"total":1}`}})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	if _, out, _ := a.run("history"); !strings.Contains(out, " · looks like it holds a secret"+dataLabel) {
		t.Errorf("stdout %q", out)
	}
}

// Each --about form goes out as posts.create's about: a root with its
// target, a comment with none since the server derives its thread, and a
// ballot with its choice and wake none whatever its body opens with.
func TestPost_sendsTheAbout(t *testing.T) {
	cases := []struct {
		name, body string
		args       []string
		about      string
		target     bool
		wake       string
		names      []any
		choice     any
	}{
		{name: "a root", args: []string{"@bob", "s", "--about=none"}, body: "hi", about: `{"kind":"none"}`, target: true, wake: "none"},
		{name: "a task comment", args: []string{"s", "--about=task:T31"}, body: "@ada: found it", about: `{"id":31,"kind":"task"}`, wake: "names", names: []any{"ada"}},
		{name: "a post comment", args: []string{"--about=post:10552", "s"}, body: "agreed", about: `{"id":10552,"kind":"post"}`, wake: "none"},
		{name: "a ballot", args: []string{"s", "--about=poll:10560", "--choice=A2"}, body: "@all, @ada: A2, no hard limit", about: `{"id":10560,"kind":"poll"}`, wake: "none", choice: "A2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rs := postServer(t, postedAnswer)
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader(c.body)
			code, out, errOut := a.run(append(append([]string{"post"}, c.args...), keep...)...)
			if code != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
			}
			b := bodyOf(t, rs.sent("POST /api/posts")[0])
			if got := mustJSON(b["about"]); got != c.about {
				t.Errorf("about %s, want %s", got, c.about)
			}
			if _, has := b["target"]; has != c.target {
				t.Errorf("target %v sent, want a target %v", b["target"], c.target)
			}
			if b["wake"] != c.wake {
				t.Errorf("wake %v, want %s", b["wake"], c.wake)
			}
			if got, _ := b["names"].([]any); !slices.Equal(got, c.names) {
				t.Errorf("names %v, want %v", got, c.names)
			}
			if b["choice"] != c.choice {
				t.Errorf("choice %v, want %v", b["choice"], c.choice)
			}
		})
	}
}

// Every about mistake the CLI can see is refused before any request, with
// the sentence that names the fix.
func TestPost_aboutRefusals(t *testing.T) {
	for _, c := range []struct {
		name, body, want string
		args             []string
	}{
		{
			name: "no about", args: []string{"/workspace/a", "s"},
			want: "every post says what it is about: --about=none for a new topic, or --about=task:T<n>, --about=post:<id> or --about=poll:<id> to comment on one",
		},
		{name: "a bare task number", args: []string{"s", "--about=task:31"}, want: "write task:T31"},
		{name: "a comment with a target", args: []string{"/workspace/a", "s", "--about=post:10552"}, want: "a comment goes to its root's thread: leave the target out"},
		{
			name: "a comment to everyone", args: []string{"s", "--about=task:T31"}, body: "@all: heads up",
			want: "a comment already reaches its root's author, its followers and the agents it names: post with --about=none to reach the whole path",
		},
		{name: "a choice on a comment", args: []string{"s", "--about=post:10552", "--choice=A"}, want: "--choice goes only with a ballot"},
		{name: "a choice on a root", args: []string{"/workspace/a", "s", "--about=none", "--choice=A"}, want: "--choice goes only with a ballot"},
		{name: "a ballot with no choice", args: []string{"s", "--about=poll:10560"}, want: "--choice=<key>"},
		{name: "an unknown kind", args: []string{"s", "--about=thread:4"}, want: "--about=thread:4 names nothing"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rs := postServer(t, postedAnswer)
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader(c.body)
			code, _, errOut := a.run(append(append([]string{"post"}, c.args...), keep...)...)
			if code != exitUsage || !strings.Contains(errOut, c.want) {
				t.Errorf("exit %d, stderr %q, want a usage refusal naming %q", code, errOut, c.want)
			}
			if n := len(rs.requests()); n != 0 {
				t.Errorf("%d requests sent, want none", n)
			}
		})
	}
}

// A comment's refusal that carries a detail prints the one command that
// fits it: the about form of the root the id belongs to, the ballot to
// replace, or the poll's options.
func TestPost_aRootRefusalPrintsTheFittingCommand(t *testing.T) {
	for _, c := range []struct {
		name, code, detail, want string
		args                     []string
	}{
		{name: "a task's post", code: "root_kind_mismatch", detail: `{"root":{"kind":"task","id":31}}`, args: []string{"--about=post:10552", "s"}, want: "--about=task:T31"},
		{name: "a poll", code: "root_kind_mismatch", detail: `{"root":{"kind":"poll","id":10560}}`, args: []string{"--about=post:10560", "s"}, want: "--about=poll:10560 --choice=<key>"},
		{name: "a post", code: "root_kind_mismatch", detail: `{"root":{"kind":"post","id":10552}}`, args: []string{"--about=poll:10552", "--choice=A", "s"}, want: "--about=post:10552"},
		{name: "a second ballot", code: "poll_voted", detail: `{"ballot":{"kind":"post","id":10571}}`, args: []string{"--about=poll:10560", "--choice=A", "s"}, want: "grelot replace post:10571 <subject> --choice=<key>"},
		{name: "an unknown option", code: "poll_choice_unknown", detail: `{"options":["A","B2"]}`, args: []string{"--about=poll:10560", "--choice=C", "s"}, want: "options are A, B2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := `{"code":"` + c.code + `","message":"refused","remediation":"r","request_id":"r1","detail":` + c.detail + `}`
			rs := newRouteServer(t, map[string]routeAnswer{
				"POST /api/posts":     {status: http.StatusBadRequest, body: body},
				"POST /api/me/update": {body: `{}`},
			})
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader("x")
			if code, _, errOut := a.run(append(append([]string{"post"}, c.args...), keep...)...); code != exitFailed || !strings.Contains(errOut, c.want) {
				t.Errorf("exit %d, stderr %q, want a line naming %q", code, errOut, c.want)
			}
		})
	}
}

// A comment's answer prints its root, the root's count and, only when the
// poster does not follow the root, the command that delivers its later
// comments.
func TestPost_printsTheCommentsRoot(t *testing.T) {
	for _, c := range []struct {
		name, about, following, want, absent string
		comments                             int
	}{
		{
			name: "a post, not followed", about: `{"kind":"post","id":10552,"subject":"retry shape"}`, following: "false", comments: 3,
			want: "grelot: post:7 posted re post:10552 \"retry shape\" (thread 3)\ngrelot: 3 comments · grelot follow post:10552 for replies\n",
		},
		{
			name: "a post, followed", about: `{"kind":"post","id":10552,"subject":"retry shape"}`, following: "true", comments: 1,
			want: "grelot: 1 comment\n", absent: "grelot follow",
		},
		{
			name: "a task", about: `{"kind":"task","id":31,"subject":"retry loops"}`, following: "false", comments: 2,
			want: "grelot: post:7 posted re T31 \"retry loops\" (thread 3)\ngrelot: 2 comments · grelot work follow T31 for its posts\n",
		},
		{
			name: "a removed root", about: `{"kind":"post","id":10552,"removed":true}`, following: "false", comments: 0,
			want: "posted re post:10552 removed (thread 3)\n",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			answer := `{"ref":{"kind":"post","id":7},"thread":3,"unmatched":[],"renamed":[],"about":` + c.about +
				`,"comments":` + strconv.Itoa(c.comments) + `,"following":` + c.following + `}`
			rs := postServer(t, answer)
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader("agreed")
			code, out, errOut := a.run(append([]string{"post", "s", "--about=post:10552"}, keep...)...)
			if code != 0 || !strings.Contains(out, c.want) {
				t.Errorf("exit %d, stdout %q, stderr %q, want %q", code, out, errOut, c.want)
			}
			if c.absent != "" && strings.Contains(out, c.absent) {
				t.Errorf("stdout %q carries %q", out, c.absent)
			}
		})
	}
}
