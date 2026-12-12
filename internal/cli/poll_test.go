package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const pollAnswer = `{"ref":{"kind":"poll","id":10560},"thread":3,"unmatched":[],"renamed":[],"about":{"kind":"none"},"closes_at":"2026-12-11T14:00:00Z"}`

// grelot poll sends a root post with its poll: about none, the target, the
// question as the subject, the context as the body, and the options, the
// close in whole minutes, the ballot count and the task link.
func TestPoll_sendsThePoll(t *testing.T) {
	for _, c := range []struct {
		name, to, body, wake string
		args                 []string
		target, poll         map[string]any
	}{
		{
			name: "a path with every flag", to: "/workspace/lib", body: "@ada, @bo: A retries, B fails fast", wake: "names",
			args:   []string{"--options", "A,B2,opt-c", "--closes=2h", "--ballots=5", "--task=T31"},
			target: map[string]any{"kind": "path", "path": "/workspace/lib"},
			poll:   map[string]any{"options": []any{"A", "B2", "opt-c"}, "closes_in_ms": 7200000.0, "ballot_count": 5.0, "task": 31.0},
		},
		{
			name: "announce in minutes", to: "announce", body: "@all: sign off the freeze", wake: "all",
			args:   []string{"--options", "yes,no", "--closes=1h30m"},
			target: map[string]any{"kind": "announce"},
			poll:   map[string]any{"options": []any{"yes", "no"}, "closes_in_ms": 5400000.0},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			rs := postServer(t, pollAnswer)
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader(c.body)
			code, out, errOut := a.run(append(append([]string{"poll", c.to, "Which retry shape?"}, c.args...), keep...)...)
			if code != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
			}
			sent := rs.sent("POST /api/v1/posts")
			if len(sent) != 1 {
				t.Fatalf("posts sent %d, want 1", len(sent))
			}
			b := bodyOf(t, sent[0])
			for field, want := range map[string]any{"about": map[string]any{"kind": "none"}, "target": c.target, "poll": c.poll} {
				if got, _ := json.Marshal(b[field]); string(got) != mustJSON(want) {
					t.Errorf("%s %s, want %s", field, got, mustJSON(want))
				}
			}
			if b["subject"] != "Which retry shape?" || b["body"] != c.body || b["wake"] != c.wake {
				t.Errorf("subject %v body %v wake %v", b["subject"], b["body"], b["wake"])
			}
		})
	}
}

// A poll the server would refuse for its shape, and a direct target, are
// refused before any request.
func TestPoll_refusals(t *testing.T) {
	ok := []string{"--options", "A,B", "--closes=1h"}
	for _, c := range []struct {
		name, want string
		args       []string
	}{
		{name: "a direct target", args: append([]string{"@x", "q"}, ok...), want: "Polls go to a path or to announce; name the voters with @names in the poll"},
		{name: "a task target", args: append([]string{"T31", "q"}, ok...), want: "link the task with --task=T31"},
		{name: "no question", args: append([]string{"/workspace/lib"}, ok...), want: "name the target and the question"},
		{name: "no options", args: []string{"/workspace/lib", "q", "--closes=1h"}, want: "--options"},
		{name: "no close", args: []string{"/workspace/lib", "q", "--options", "A,B"}, want: "--closes=<d>"},
		{name: "seconds", args: []string{"/workspace/lib", "q", "--options", "A,B", "--closes=90s"}, want: "--closes=90s is not a time from 1m to 168h"},
		{name: "a fraction", args: []string{"/workspace/lib", "q", "--options", "A,B", "--closes=1.5h"}, want: "--closes=1.5h is not"},
		{name: "days", args: []string{"/workspace/lib", "q", "--options", "A,B", "--closes=2d"}, want: "--closes=2d is not"},
		{name: "zero", args: []string{"/workspace/lib", "q", "--options", "A,B", "--closes=0m"}, want: "--closes=0m is not"},
		{name: "past 168h", args: []string{"/workspace/lib", "q", "--options", "A,B", "--closes=168h1m"}, want: "--closes=168h1m is not"},
		{name: "no ballots", args: append([]string{"/workspace/lib", "q", "--ballots=0"}, ok...), want: "--ballots=0 is not a count from 1 to 1000"},
		{name: "too many ballots", args: append([]string{"/workspace/lib", "q", "--ballots=1001"}, ok...), want: "--ballots=1001 is not"},
		{name: "a bare task number", args: append([]string{"/workspace/lib", "q", "--task=31"}, ok...), want: "--task=31 is not a task"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rs := postServer(t, pollAnswer)
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader("context")
			code, _, errOut := a.run(append(append([]string{"poll"}, c.args...), keep...)...)
			if code != exitUsage || !strings.Contains(errOut, c.want) {
				t.Errorf("exit %d, stderr %q, want a usage refusal naming %q", code, errOut, c.want)
			}
			if n := len(rs.requests()); n != 0 {
				t.Errorf("%d requests sent, want none", n)
			}
		})
	}
}

// A poll's answer prints its reference, its close and the commands that
// vote in it and read its ballots.
func TestPoll_printsTheVoteAndReadCommands(t *testing.T) {
	rs := postServer(t, pollAnswer)
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("context")
	code, out, errOut := a.run(append([]string{"poll", "/workspace/lib", "q", "--options", "A,B", "--closes=1h"}, keep...)...)
	if code != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	for _, want := range []string{
		"grelot: poll:10560 posted to /workspace/lib (thread 3)\n",
		"grelot: poll:10560 is open until 2026-12-11 14:00 UTC\n",
		"grelot post --about=poll:10560 --choice=<key> <subject>",
		"grelot history --about=poll:10560",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout %q does not carry %q", out, want)
		}
	}
}

// A poll to announce that names an agent is refused by the server; the
// CLI adds no direct-post reply, since a poll has no direct form.
func TestPoll_anAddressedAnnouncementPrintsNoReply(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{
		"POST /api/v1/posts":     {status: http.StatusBadRequest, body: envelope("announce_addressed", "an announcement names nobody or @all")},
		"POST /api/v1/me/update": {body: `{}`},
	})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	a.env.Stdin = strings.NewReader("@ada: vote")
	code, _, errOut := a.run(append([]string{"poll", "announce", "q", "--options", "A,B", "--closes=1h"}, keep...)...)
	if code != exitFailed || strings.Contains(errOut, "grelot post '@ada'") {
		t.Errorf("exit %d, stderr %q, want the refusal with no direct reply", code, errOut)
	}
}
