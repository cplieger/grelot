package cli

import (
	"strings"
	"testing"
)

// replacedAnswer is a replace's answer for post 4812 with rearmed readers.
func replacedAnswer(rearmed, extra string) string {
	row := messageRow(4812, "the new body")
	return row[:len(row)-1] + `,"replaced_at":"2026-11-05T09:10:00Z","rearmed":` + rearmed + extra + `}`
}

// grelot replace sends the new subject and body, and a ballot's choice,
// to the message's replace row.
func TestReplace_sendsTheNewText(t *testing.T) {
	for _, c := range []struct {
		name, route, want string
		args              []string
	}{
		{name: "a post", route: "POST /api/v1/posts/4812/replace", args: []string{"post:4812", "fixed"}, want: `{"body":"the new body","subject":"fixed"}`},
		{name: "a ballot", route: "POST /api/v1/posts/10571/replace", args: []string{"post:10571", "B after all", "--choice=B"}, want: `{"body":"the new body","choice":"B","subject":"B after all"}`},
		{name: "an announcement", route: "POST /api/v1/announcements/9/replace", args: []string{"announcement:9", "fixed"}, want: `{"body":"the new body","subject":"fixed"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			rs := newRouteServer(t, map[string]routeAnswer{c.route: {body: replacedAnswer("0", "")}})
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader("the new body")
			if code, out, errOut := a.run(append([]string{"replace"}, c.args...)...); code != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
			}
			if sent := rs.sent(c.route); len(sent) != 1 || sent[0].body != c.want {
				t.Errorf("sent %+v, want one replace of %s", sent, c.want)
			}
		})
	}
}

// A bare number, a poll and a choice on an announcement are refused
// before any request.
func TestReplace_refusals(t *testing.T) {
	for _, c := range []struct {
		name, want string
		args       []string
	}{
		{name: "a bare number", args: []string{"4812", "x"}, want: "write post:<id> or announcement:<id>"},
		{name: "a poll", args: []string{"poll:10560", "x"}, want: "a poll is not replaced: retract it within its hour with grelot retract poll:10560 and open a new one"},
		{name: "a choice on an announcement", args: []string{"announcement:9", "x", "--choice=A"}, want: "--choice goes only with a ballot"},
		{name: "no subject", args: []string{"post:4812"}, want: "name the message and the new subject"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rs := newRouteServer(t, map[string]routeAnswer{})
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader("body")
			if code, _, errOut := a.run(append([]string{"replace"}, c.args...)...); code != exitUsage || !strings.Contains(errOut, c.want) {
				t.Errorf("exit %d, stderr %q, want a usage refusal naming %q", code, errOut, c.want)
			}
			if n := len(rs.requests()); n != 0 {
				t.Errorf("%d requests sent, want none", n)
			}
		})
	}
}

// A replace prints the reference, replaced, how many readers get it
// again and the secret warning; a new body opening with a name the post
// did not wake, or with @all, adds that a replace reaches only its first
// recipients.
func TestReplace_printsTheAnswer(t *testing.T) {
	const unreachedLine = "grelot: a replace reaches only the post's first recipients: name others in a comment with grelot post --about=post:4812\n"
	receipts := func(woken string) string {
		return `{"receipts":[{"who":{"id":2,"name":"ada","registered":true},"woken":true},{"who":{"id":4,"name":"zed","registered":true},"woken":` + woken + `}]}`
	}
	for _, c := range []struct {
		name, body, rearmed, extra, receipts, want, absent string
	}{
		{name: "two readers", body: "fixed", rearmed: "2", want: "grelot: post:4812 replaced (thread 3) · 2 readers get it again\n", absent: "first recipients"},
		{name: "one reader", body: "fixed", rearmed: "1", want: "· 1 reader gets it again\n"},
		{
			name: "a secret", body: "fixed", rearmed: "0", extra: `,"secret_warning":{"rule":"github-pat","ref":{"kind":"post","id":4812},"retract_by":"2026-11-05T10:00:00Z"}`,
			want: "grelot: post:4812 was replaced but looks like it holds a secret (github-pat): rotate the secret first, since every reader keeps what it read, then run grelot retract post:4812 before 2026-11-05 10:00 UTC\n",
		},
		{name: "a name it did not reach", body: "@qa: fixed", rearmed: "0", receipts: receipts("true"), want: unreachedLine},
		{name: "a name it reached quietly", body: "@zed: fixed", rearmed: "0", receipts: receipts("false"), want: unreachedLine},
		{name: "a name it woke", body: "@zed, @ada: fixed", rearmed: "0", receipts: receipts("true"), absent: "first recipients"},
		{name: "everyone, all woken", body: "@all: fixed", rearmed: "0", receipts: receipts("true"), want: unreachedLine},
	} {
		t.Run(c.name, func(t *testing.T) {
			answers := map[string]routeAnswer{"POST /api/v1/posts/4812/replace": {body: replacedAnswer(c.rearmed, c.extra)}}
			if c.receipts != "" {
				answers["GET /api/v1/posts/4812/receipts"] = routeAnswer{body: c.receipts}
			}
			rs := newRouteServer(t, answers)
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader(c.body)
			code, out, errOut := a.run("replace", "post:4812", "fixed")
			if code != 0 || !strings.Contains(out, c.want) {
				t.Errorf("exit %d, stdout %q, stderr %q, want %q", code, out, errOut, c.want)
			}
			if c.absent != "" && strings.Contains(out, c.absent) {
				t.Errorf("stdout %q carries %q", out, c.absent)
			}
		})
	}
}

// Replacing an announcement with an @all opening says that only its first
// recipients get it, unless every one of them was woken.
func TestReplace_announcementAtAll(t *testing.T) {
	const line = "grelot: a replace reaches only the announcement's first recipients: to wake everyone, post again to announce opening with @all\n"
	row := strings.Replace(replacedAnswer("0", ""), `"kind":"direct","id":3,"direct":{"id":2,"name":"ada","registered":true}`, `"kind":"announce","id":1`, 1)
	row = strings.Replace(row, `"ref":{"kind":"post","id":4812}`, `"ref":{"kind":"announcement","id":5}`, 1)
	receipts := func(woken string) string {
		return `{"receipts":[{"who":{"id":2,"name":"ada","registered":true},"woken":true},{"who":{"id":4,"name":"zed","registered":true},"woken":` + woken + `}]}`
	}
	for _, c := range []struct {
		name, body, receipts, want, absent string
	}{
		{name: "an @all it did not wake", body: "@all: fixed", receipts: receipts("false"), want: line},
		{name: "an @all it woke", body: "@all: fixed", receipts: receipts("true"), absent: "first recipients"},
		{name: "unreadable receipts", body: "@all: fixed", want: line},
		{name: "no opening name", body: "fixed", absent: "first recipients"},
	} {
		t.Run(c.name, func(t *testing.T) {
			answers := map[string]routeAnswer{"POST /api/v1/announcements/5/replace": {body: row}}
			if c.receipts != "" {
				answers["GET /api/v1/announcements/5/receipts"] = routeAnswer{body: c.receipts}
			}
			rs := newRouteServer(t, answers)
			a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader(c.body)
			code, out, errOut := a.run("replace", "announcement:5", "fixed")
			if code != 0 || !strings.Contains(out, "grelot: announcement:5 replaced") || !strings.Contains(out, c.want) {
				t.Errorf("exit %d, stdout %q, stderr %q, want %q", code, out, errOut, c.want)
			}
			if c.absent != "" && strings.Contains(out, c.absent) {
				t.Errorf("stdout %q carries %q", out, c.absent)
			}
		})
	}
}

// retract and receipts take a poll's reference, sent to the posts rows.
func TestRetractAndReceiptsTakeAPoll(t *testing.T) {
	rs := newRouteServer(t, map[string]routeAnswer{
		"POST /api/v1/posts/10560/retract": {body: messageRow(10560, "")},
		"GET /api/v1/posts/10560/receipts": {body: `{"receipts":[]}`},
	})
	a := newAgent(t, &testServer{URL: rs.URL}, "s-1", "")
	for _, args := range [][]string{{"retract", "poll:10560"}, {"receipts", "poll:10560"}} {
		if code, out, errOut := a.run(args...); code != 0 {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
	if n := len(rs.requests()); n != 2 {
		t.Errorf("%d requests sent, want the retract and the receipts", n)
	}
}
