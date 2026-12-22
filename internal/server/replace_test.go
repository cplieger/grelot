package server

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/grelot/v2/docs"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/store"
)

// A replace takes a new subject, body and, on a ballot, choice; every
// field that decided the post's routing is refused, and each store
// refusal answers its code and status.
func TestReplaceRefusals(t *testing.T) {
	for _, field := range []string{"target", "about", "wake", "poll", "names", "notify_read", "by"} {
		t.Run(field+" is unknown", func(t *testing.T) {
			h := newHarness(t)
			body := map[string]any{"subject": "fixed", field: json.RawMessage(`{}`)}
			rec := h.serve(req(t, http.MethodPost, "/api/posts/1/replace", "key k1", "test:s-ada", body))
			env := envelope(t, rec)
			if rec.Code != http.StatusBadRequest || !hasField(env, field, errcode.FieldUnknown) || len(h.msg.replaces) != 0 {
				t.Errorf("answer %d %s %+v, want 400 with {%s, unknown} and no replace", rec.Code, env.Code, env.Fields, field)
			}
		})
	}
	t.Run("choice on an announcement", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodPost, "/api/announcements/1/replace", "key k1", "test:s-ada", map[string]any{"subject": "fixed", "choice": "A"}))
		env := envelope(t, rec)
		if rec.Code != http.StatusBadRequest || env.Code != codeInvalidBody || len(env.Fields) != 1 || !hasField(env, "choice", errcode.FieldUnknown) || len(h.msg.replaces) != 0 {
			t.Errorf("answer %d %s %+v, want 400 invalid_body {choice, unknown} and no replace", rec.Code, env.Code, env.Fields)
		}
	})
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   errcode.Code
		field  string
	}{
		{name: "choice on a post that is not a ballot", err: store.ErrChoiceNotBallot, status: http.StatusBadRequest, code: codeInvalidBody, field: "choice"},
		{name: "not found", err: store.ErrNotFound, status: http.StatusNotFound, code: "not_found"},
		{name: "not the sender", err: store.ErrNotSender, status: http.StatusForbidden, code: store.CodeNotSender},
		{name: "past the window", err: store.ErrRetractClosed, status: http.StatusConflict, code: store.CodeRetractClosed},
		{name: "a tombstone", err: store.ErrReplaceRemoved, status: http.StatusConflict, code: store.CodeReplaceRemoved},
		{name: "a poll", err: store.ErrReplacePoll, status: http.StatusConflict, code: store.CodeReplacePoll},
		{name: "a closed poll's ballot", err: &store.RootError{Err: store.ErrPollClosed, ClosesAt: fakeNow}, status: http.StatusConflict, code: store.CodePollClosed},
		{name: "an undeclared choice", err: &store.RootError{Err: store.ErrPollChoiceUnknown, Options: []string{"A", "B"}}, status: http.StatusBadRequest, code: store.CodePollChoiceUnknown, field: "choice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.msg.replaceErr = tc.err
			rec := h.serve(req(t, http.MethodPost, "/api/posts/1/replace", "key k1", "test:s-ada", map[string]any{"subject": "fixed", "choice": "C"}))
			env := envelope(t, rec)
			if rec.Code != tc.status || env.Code != tc.code {
				t.Errorf("answer %d %s (%s), want %d %s", rec.Code, env.Code, env.Message, tc.status, tc.code)
			}
			want := tc.code
			if want == codeInvalidBody {
				want = errcode.FieldUnknown
			}
			if tc.field != "" && !hasField(env, tc.field, want) {
				t.Errorf("fields %+v, want {%s, %s}", env.Fields, tc.field, want)
			}
			if tc.field == "" && len(env.Fields) != 0 {
				t.Errorf("fields %+v, want none", env.Fields)
			}
		})
	}
}

// Each row's error union holds the codes its row answers and no other:
// the replace codes only on the replace rows, the poll codes of a replace
// only on the posts row, and a follow's root codes without the ballot's.
func TestRowUnions(t *testing.T) {
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Codes map[string]json.RawMessage `json:"x-error-codes"`
			} `json:"responses"`
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(docs.OpenAPI, &doc); err != nil {
		t.Fatal(err)
	}
	codes := map[string][]string{}
	for _, ops := range doc.Paths {
		for _, op := range ops {
			for _, r := range op.Responses {
				for c := range r.Codes {
					codes[op.OperationID] = append(codes[op.OperationID], c)
				}
			}
		}
	}
	replace := []string{"not_found", "post_not_sender", "retract_window_closed", "replace_removed", "invalid_body"}
	for _, tc := range []struct {
		row       string
		has, lack []string
	}{
		{row: "posts.replace", has: append(slices.Clone(replace), "replace_poll", "root_unknown", "poll_closed", "poll_choice_unknown"), lack: []string{"poll_voted", "poll_unreached"}},
		{row: "announcements.replace", has: replace, lack: []string{"replace_poll", "poll_closed", "poll_choice_unknown"}},
		{row: "posts.retract", has: []string{"retract_window_closed", "post_not_sender"}, lack: []string{"replace_removed", "replace_poll"}},
		{row: "posts.delete", lack: []string{"replace_removed", "replace_poll", "retract_window_closed", "post_not_sender"}},
		{row: "subscriptions.follow", has: []string{"root_unknown", "root_kind_mismatch", "root_elsewhere"}, lack: []string{"poll_closed", "poll_voted", "poll_unreached", "poll_choice_unknown"}},
		{row: "posts.create", has: []string{"root_unknown", "poll_closed", "poll_unreached", "poll_choice_unknown", "poll_voted"}, lack: []string{"replace_removed", "replace_poll"}},
	} {
		t.Run(tc.row, func(t *testing.T) {
			got := codes[tc.row]
			for _, c := range tc.has {
				if !slices.Contains(got, c) {
					t.Errorf("%s lacks %s: %v", tc.row, c, got)
				}
			}
			for _, c := range tc.lack {
				if slices.Contains(got, c) {
					t.Errorf("%s lists %s", tc.row, c)
				}
			}
		})
	}
}

// A replace sends the store the new text under the caller's identity and
// answers the row as its sender reads it, with replaced_at and rearmed;
// a replacement matching a secret pattern answers the rule, the ref and
// the retract deadline. One line is logged per committed replace, naming
// no text, and none for a repeat, secret-shaped or not.
func TestReplaceAnswer(t *testing.T) {
	var logged bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	h := newHarness(t)
	h.msg.rearmed = 2
	rec := h.serve(req(t, http.MethodPost, "/api/posts/1/replace", "key k1", "test:s-ada", map[string]any{"subject": "fixed", "body": "the right hash"}))
	if rec.Code != http.StatusOK {
		t.Fatalf("answer %d %s, want 200", rec.Code, rec.Body)
	}
	got := decode[ReplaceAnswer](t, rec)
	ref := ids.MessageRef{Kind: ids.MessagePost, ID: 1}
	if want := []store.Replace{{Ref: ref, By: 2, Subject: "fixed", Body: "the right hash"}}; !slices.EqualFunc(h.msg.replaces, want, func(a, b store.Replace) bool {
		return a.Ref == b.Ref && a.By == b.By && a.Subject == b.Subject && a.Body == b.Body && a.Choice == nil && !a.SecretWarned
	}) {
		t.Errorf("store replaces %+v, want %+v", h.msg.replaces, want)
	}
	if got.Ref != ref || got.Subject == nil || *got.Subject != "fixed" || got.ReplacedAt == nil || !got.ReplacedAt.Equal(fakeNow) || got.Rearmed != 2 || got.SecretWarning != nil {
		t.Errorf("answer %s, want post:1 with the new subject, replaced_at, rearmed 2 and no secret_warning", rec.Body)
	}
	t.Run("a ballot's choice", func(t *testing.T) {
		h.serve(req(t, http.MethodPost, "/api/posts/1/replace", "key k1", "test:s-ada", map[string]any{"subject": "B after all", "choice": "B"}))
		if c := h.msg.replaces[len(h.msg.replaces)-1].Choice; c == nil || *c != "B" {
			t.Errorf("store choice %v, want B", c)
		}
	})
	t.Run("a secret-shaped replacement", func(t *testing.T) {
		rec := h.serve(req(t, http.MethodPost, "/api/posts/1/replace", "key k1", "test:s-ada", map[string]any{"subject": "fixed", "body": secretBody}))
		w := decode[ReplaceAnswer](t, rec).SecretWarning
		if w == nil || w.Rule != "github-pat" || w.Ref != ref || w.RetractBy == nil || !w.RetractBy.Equal(time.Unix(0, 0).Add(time.Hour)) || !h.msg.replaces[len(h.msg.replaces)-1].SecretWarned {
			t.Errorf("answer %s, want github-pat on post:1 until an hour after its posting, and the row marked warned", rec.Body)
		}
	})
	t.Run("a repeat logs nothing", func(t *testing.T) {
		h.msg.unchanged = true
		before := strings.Count(logged.String(), "message replaced")
		secrets := strings.Count(logged.String(), "post matched a secret pattern")
		if rec := h.serve(req(t, http.MethodPost, "/api/posts/1/replace", "key k1", "test:s-ada", map[string]any{"subject": "fixed", "body": secretBody})); rec.Code != http.StatusOK || decode[ReplaceAnswer](t, rec).SecretWarning == nil {
			t.Fatalf("repeat answered %d %s, want 200 with its secret_warning", rec.Code, rec.Body)
		}
		if n := strings.Count(logged.String(), "message replaced"); n != before {
			t.Errorf("a repeat logged %d more replace lines", n-before)
		}
		if n := strings.Count(logged.String(), "post matched a secret pattern"); n != secrets {
			t.Errorf("a repeat logged %d more secret lines", n-secrets)
		}
	})
	lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
	var replaced []string
	for _, l := range lines {
		if strings.Contains(l, "message replaced") {
			replaced = append(replaced, l)
		}
	}
	if len(replaced) != 3 || !strings.Contains(replaced[0], "ref=post:1") || !strings.Contains(replaced[0], "rearmed=2") || strings.Contains(logged.String(), "the right hash") {
		t.Errorf("replace lines %q, want three naming post:1 and rearmed=2, and no text", replaced)
	}
	t.Run("an announcement", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodPost, "/api/announcements/1/replace", "key k1", "test:s-ada", map[string]any{"subject": "fixed"}))
		if got := decode[ReplaceAnswer](t, rec); rec.Code != http.StatusOK || got.Ref != (ids.MessageRef{Kind: ids.MessageAnnouncement, ID: 1}) {
			t.Errorf("answer %d %s, want announcement:1", rec.Code, rec.Body)
		}
	})
	t.Run("the owner's session has no replace", func(t *testing.T) {
		h := newHarness(t)
		if rec := h.serve(req(t, http.MethodPost, "/api/posts/1/replace", "session s1", "", map[string]any{"subject": "fixed"})); rec.Code != http.StatusForbidden {
			t.Errorf("answer %d %s, want 403", rec.Code, rec.Body)
		}
	})
}

// A read row carries replaced_at when the store sets it for the reader.
func TestRowsCarryReplacedAt(t *testing.T) {
	at := fakeNow.Add(-time.Minute)
	rows := messageRowsOf(nil, []store.Message{{ReplacedAt: at}, {}})
	if rows[0].ReplacedAt == nil || !rows[0].ReplacedAt.Equal(at) || rows[1].ReplacedAt != nil {
		t.Errorf("replaced_at %v and %v, want %v then none", rows[0].ReplacedAt, rows[1].ReplacedAt, at)
	}
}

// An ack hands the store the commit stamp head its page's read saw, which
// the sealed token carries whatever the clock reads at either call, so a
// post replaced after that read stays unread.
func TestAckCarriesThePagesHead(t *testing.T) {
	s, h := newServer(nil, fakeNow)
	clock := fakeNow
	s.now = func() time.Time { return clock }
	h.serving(t, s)
	h.msg.onInbox = func() { clock = fakeNow.Add(time.Second) }
	in := readInbox(t, h, "/api/inbox")
	clock = fakeNow.Add(time.Minute)
	if rec := ackAs(t, h, "key k1", "test:s-ada", in.Token); rec.Code != http.StatusNoContent {
		t.Fatalf("ack answered %d %s", rec.Code, rec.Body)
	}
	if want := []store.Ack{{At: clock, Head: fakeHead, Lo: 4, Hi: 5}}; !slices.Equal(h.msg.acks, want) {
		t.Errorf("acks %+v, want %+v", h.msg.acks, want)
	}
}
