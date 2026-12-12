package server

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// pollBody is a poll to /workspace/x with options A, B and C, closing in
// an hour.
func pollBody() map[string]any {
	b := postBody(rule.WakeNone)
	b["poll"] = map[string]any{"options": []string{"A", "B", "C"}, "closes_in_ms": 3_600_000}
	return b
}

// Every shape refusal of a poll answers its field and code, under the
// decoder's invalid_body for a bound the document publishes and under
// body_fields_conflict otherwise; nothing is posted.
func TestPollShape(t *testing.T) {
	poll := func(f func(p map[string]any)) map[string]any {
		b := pollBody()
		f(b["poll"].(map[string]any))
		return b
	}
	for _, tc := range []struct {
		body        map[string]any
		name, field string
		envelope    errcode.Code
		code        errcode.Code
	}{
		{name: "one option", body: poll(func(p map[string]any) { p["options"] = []string{"A"} }), field: "poll.options", code: errcode.FieldRange, envelope: "invalid_body"},
		{name: "eleven options", body: poll(func(p map[string]any) {
			p["options"] = []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J", "K"}
		}), field: "poll.options", code: errcode.FieldRange, envelope: "invalid_body"},
		{name: "a key with a space", body: poll(func(p map[string]any) { p["options"] = []string{"a b", "B"} }), field: "poll.options[0]", code: errcode.FieldPattern},
		{name: "a key starting with a dash", body: poll(func(p map[string]any) { p["options"] = []string{"A", "-b"} }), field: "poll.options[1]", code: errcode.FieldPattern},
		{name: "a repeated key", body: poll(func(p map[string]any) { p["options"] = []string{"A", "A"} }), field: "poll.options[1]", code: errcode.FieldDuplicate},
		{name: "no close", body: poll(func(p map[string]any) { delete(p, "closes_in_ms") }), field: "poll.closes_in_ms", code: errcode.FieldRequired},
		{name: "a close of 90500 ms", body: poll(func(p map[string]any) { p["closes_in_ms"] = 90_500 }), field: "poll.closes_in_ms", code: CodeNotWholeMinutes, envelope: CodeNotWholeMinutes},
		{name: "a close of zero", body: poll(func(p map[string]any) { p["closes_in_ms"] = 0 }), field: "poll.closes_in_ms", code: errcode.FieldRange, envelope: "invalid_body"},
		{name: "a close past 7 days", body: poll(func(p map[string]any) { p["closes_in_ms"] = 604_860_000 }), field: "poll.closes_in_ms", code: errcode.FieldRange, envelope: "invalid_body"},
		{name: "a ballot count of zero", body: poll(func(p map[string]any) { p["ballot_count"] = 0 }), field: "poll.ballot_count", code: errcode.FieldRange, envelope: "invalid_body"},
		{name: "a ballot count of 1001", body: poll(func(p map[string]any) { p["ballot_count"] = 1001 }), field: "poll.ballot_count", code: errcode.FieldRange, envelope: "invalid_body"},
		{name: "about a task", body: func() map[string]any {
			b := pollBody()
			delete(b, "target")
			b["about"] = map[string]any{"kind": "task", "id": 3}
			return b
		}(), field: "about.kind", code: errcode.FieldEnum},
		{name: "a direct target", body: func() map[string]any {
			b := pollBody()
			b["target"] = map[string]any{"kind": "direct", "name": "x"}
			return b
		}(), field: "target", code: errcode.FieldEnum},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodPost, "/api/v1/posts", "key k1", "s-ada", tc.body))
			want := tc.envelope
			if want == "" {
				want = codeBodyFields
			}
			if env := envelope(t, rec); rec.Code != http.StatusBadRequest || env.Code != want || !hasField(env, tc.field, tc.code) {
				t.Errorf("answer %d %s %+v, want 400 %s with {%s, %s}", rec.Code, env.Code, env.Fields, want, tc.field, tc.code)
			}
			if len(h.msg.posts) != 0 {
				t.Errorf("%d posts stored, want none", len(h.msg.posts))
			}
		})
	}
}

// A poll goes to the store with its options in order, its close as a
// duration, its ballot count and its task; the answer's ref is the poll's
// and carries its close. A task the store does not find is refused on
// poll.task.
func TestPollCreate(t *testing.T) {
	h := newHarness(t)
	b := pollBody()
	b["poll"].(map[string]any)["ballot_count"] = 5
	b["poll"].(map[string]any)["task"] = 31
	rec := h.serve(req(t, http.MethodPost, "/api/v1/posts", "key k1", "s-ada", b))
	if rec.Code != http.StatusCreated || len(h.msg.posts) != 1 {
		t.Fatalf("answer %d %s, posts %+v", rec.Code, rec.Body, h.msg.posts)
	}
	switch p := h.msg.posts[0].Poll; {
	case p == nil:
		t.Fatal("stored no poll")
	case len(p.Options) != 3 || p.Options[0] != "A" || p.Options[1] != "B" || p.Options[2] != "C":
		t.Errorf("stored options %q, want [A B C]", p.Options)
	case p.ClosesIn != time.Hour || p.BallotCount != 5 || p.Task != 31:
		t.Errorf("stored poll %+v, want an hour, ballot count 5 and task 31", p)
	}
	a := decode[PostAnswer](t, rec)
	if a.Ref.Kind != wire.MessagePoll || a.ClosesAt == nil || !a.ClosesAt.Equal(time.Unix(0, 0).Add(time.Hour)) {
		t.Errorf("answer ref %+v closes_at %v, want a poll closing an hour after its post", a.Ref, a.ClosesAt)
	}
	t.Run("a task not in work", func(t *testing.T) {
		h := newHarness(t)
		h.msg.postErr = store.ErrRootUnknown
		b := pollBody()
		b["poll"].(map[string]any)["task"] = 999
		rec := h.serve(req(t, http.MethodPost, "/api/v1/posts", "key k1", "s-ada", b))
		if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != "root_unknown" || !hasField(env, "poll.task", "root_unknown") {
			t.Errorf("answer %d %s %+v, want 404 root_unknown with {poll.task, root_unknown}", rec.Code, env.Code, env.Fields)
		}
	})
}

// A poll row carries every poll member; the about read of a poll by
// choice answers the root's counts for every option beside the page of
// that choice's ballots.
func TestPollRows(t *testing.T) {
	h := newHarness(t)
	closes := time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC)
	poll := msgs()[1]
	poll.ID = 10560
	poll.Poll = &store.Poll{
		Options: []rule.OptionCount{{Option: "A", Count: 3}, {Option: "B", Count: 1}, {Option: "C"}}, ClosesAt: closes, Closed: true, BallotCount: 5, Task: 31,
		Result: &rule.PollResult{Outcome: rule.OutcomeWon, Options: []string{"A"}},
		Mine:   &store.MyBallot{Ref: wire.MessageRef{Kind: wire.MessagePost, ID: 10561}, Choice: "A", ReplaceBy: closes},
	}
	ballot := func(id wire.MessageID, choice string) store.Message {
		m := msgs()[0]
		m.ID, m.Choice, m.About = id, choice, store.About{Kind: rule.AboutPoll, ID: 10560, Subject: "s"}
		return m
	}
	h.msg.root = &store.HistoryRoot{Message: &poll}
	h.msg.comments = []store.Message{ballot(10561, "A"), ballot(10562, "B"), ballot(10563, "A")}
	rec := h.serve(req(t, http.MethodGet, "/api/v1/history?about=poll:10560&choice=A", "key k1", "s-ada", nil))
	var page struct {
		Root struct {
			Message map[string]json.RawMessage `json:"message"`
		} `json:"root"`
		Items []MessageRow `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("answer %d %s: %v", rec.Code, rec.Body, err)
	}
	want := `{"closes_at":"2026-12-11T14:00:00Z","ballot_count":5,"task":{"kind":"task","id":31},"result":{"outcome":"won","options":["A"]},` +
		`"mine":{"replace_by":"2026-12-11T14:00:00Z","choice":"A","ref":{"kind":"post","id":10561}},"state":"closed",` +
		`"options":[{"option":"A","count":3},{"option":"B","count":1},{"option":"C","count":0}]}`
	if got := string(page.Root.Message["poll"]); got != want {
		t.Errorf("root poll\n%s\nwant\n%s", got, want)
	}
	if got := string(page.Root.Message["ref"]); got != `{"kind":"poll","id":10560}` {
		t.Errorf("root ref %s, want the poll's", got)
	}
	if len(page.Items) != 2 || *page.Items[0].Choice != "A" || *page.Items[1].Choice != "A" {
		t.Errorf("items %+v, want the two ballots of A", page.Items)
	}
	t.Run("an open poll", func(t *testing.T) {
		r := pollRow(&store.Poll{Options: []rule.OptionCount{{Option: "A"}, {Option: "B"}}, ClosesAt: closes})
		if r.State != PollOpen || r.Result != nil || r.Mine != nil || r.BallotCount != nil || r.Task != nil {
			t.Errorf("open poll row %+v, want state open and no result, mine, ballot count or task", r)
		}
	})
}
