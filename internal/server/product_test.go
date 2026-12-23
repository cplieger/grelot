package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/docs"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store/product"
	"github.com/cplieger/grelot/v2/internal/wire"
)

var (
	_ Identities   = (*product.Identities)(nil)
	_ Messages     = (*product.Messages)(nil)
	_ Reservations = (*product.Reservations)(nil)
	_ Tasks        = (*product.Tasks)(nil)
	_ Agents       = (*product.Agents)(nil)
	_ Hooks        = (*product.Hooks)(nil)
	_ Stats        = (*product.Stats)(nil)
)

// productServer is a Server over one product file under t.TempDir(),
// composed as a store with no change feed serves it.
type productServer struct {
	*harness
	file   *product.File
	stores Stores
}

// newProductServer creates the file, closed at cleanup, and skips the
// test on a system bolttable opens no store on.
func newProductServer(t *testing.T) *productServer {
	t.Helper()
	return newProductServerAt(t, nil)
}

// newProductServerAt is newProductServer with a store whose writes read
// now, nil being time.Now.
func newProductServerAt(t *testing.T, now func() time.Time) *productServer {
	t.Helper()
	f, err := product.Create(t.Context(), filepath.Join(t.TempDir(), "grelot.db"), product.Options{
		Logger: slog.New(slog.DiscardHandler), Build: "test", Now: now, Fatal: func(error) { t.Error("the store ended the process") },
	})
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skipf("bolttable opens no store here: %v", err)
	}
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 10*time.Second)
		defer cancel()
		_ = f.Close(ctx)
	})
	ps := &productServer{harness: &harness{}, file: f, stores: Stores{
		Identities: f.Identities(), Messages: f.Messages(), Reservations: f.Reservations(), Tasks: f.Tasks(),
		Agents: f.Agents(), Wakes: noWakes{}, Hooks: f.Hooks(), Stats: f.Stats(),
	}}
	ps.restart(t)
	return ps
}

// restart serves a new Server over the same file, as a process restart
// does: nothing held in memory carries over.
func (ps *productServer) restart(t *testing.T) {
	t.Helper()
	ps.serving(t, New(&Config{Stores: ps.stores, Version: testVersion}))
}

// register registers name for key and session, failing t otherwise.
func (ps *productServer) register(t *testing.T, key, session string, name wire.Name, paths ...wire.WorkPath) {
	t.Helper()
	body := map[string]any{"name": name}
	if paths != nil {
		body["paths"] = paths
	}
	rec := ps.serve(req(t, http.MethodPost, "/api/register", "key "+key, session, body))
	if rec.Code != http.StatusCreated {
		t.Fatalf("register %s: %d %s", name, rec.Code, rec.Body)
	}
}

// people registers ada (k1, test:s-ada), working on /workspace/x, and bob
// (k2, s-bob), the identities the fakes start with.
func (ps *productServer) people(t *testing.T) *productServer {
	t.Helper()
	ps.register(t, "k1", "test:s-ada", "ada", "/workspace/x")
	ps.register(t, "k2", "test:s-bob", "bob")
	return ps
}

// TestStoresAnswerAlike runs the store-independent handler cases over the
// fakes and over the product file, with ada and bob registered in both.
func TestStoresAnswerAlike(t *testing.T) {
	kinds := []struct {
		build func(t *testing.T) *harness
		name  string
	}{
		{name: "fakes", build: func(t *testing.T) *harness { return newHarness(t) }},
		{name: "product", build: func(t *testing.T) *harness { return newProductServer(t).people(t).harness }},
	}
	for _, kind := range kinds {
		t.Run(kind.name, func(t *testing.T) {
			t.Run("a post naming nobody lists the name unmatched", func(t *testing.T) {
				h := kind.build(t)
				rec := h.serve(req(t, http.MethodPost, "/api/posts", "key k2", "test:s-bob", postBody(rule.WakeNames, "zed")))
				if rec.Code != http.StatusCreated {
					t.Fatalf("post: %d %s", rec.Code, rec.Body)
				}
				if got := decode[PostAnswer](t, rec); len(got.Unmatched) != 1 || got.Unmatched[0] != "zed" {
					t.Errorf("unmatched %v, want [zed]", got.Unmatched)
				}
			})
			t.Run("a name outside the grammar is refused", func(t *testing.T) {
				h := kind.build(t)
				rec := h.serve(req(t, http.MethodPost, "/api/register", "key k9", "test:s-new", map[string]any{"name": "ada/review"}))
				if env := envelope(t, rec); rec.Code != http.StatusBadRequest || env.Code != codeInvalidBody || !hasField(env, fieldName, "pattern") {
					t.Errorf("answer %d %s %+v, want 400 invalid_body with a name pattern field", rec.Code, env.Code, env.Fields)
				}
			})
			t.Run("a session no identity holds acts as nobody", func(t *testing.T) {
				h := kind.build(t)
				rec := h.serve(req(t, http.MethodGet, "/api/inbox", "key k1", "test:s-nobody", nil))
				if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != codeNotFound {
					t.Errorf("answer %d %s, want 404 not_found", rec.Code, env.Code)
				}
			})
			t.Run("me answers the session's identity", func(t *testing.T) {
				h := kind.build(t)
				rec := h.serve(req(t, http.MethodGet, "/api/me", "key k1", "test:s-ada", nil))
				if got := decode[MeAnswer](t, rec); got.State != "live" || got.Identity == nil || got.Identity.Name != "ada" {
					t.Errorf("me answered %d %s, want ada live", rec.Code, rec.Body)
				}
			})
		})
	}
}

// postAs posts body as key and session, answering the post.
func postAs(t *testing.T, h *harness, key, session string, body map[string]any) PostAnswer {
	t.Helper()
	rec := h.serve(req(t, http.MethodPost, "/api/posts", "key "+key, session, body))
	if rec.Code != http.StatusCreated {
		t.Fatalf("post: %d %s", rec.Code, rec.Body)
	}
	return decode[PostAnswer](t, rec)
}

// A root post's names wake wakes only its names, a mentions-level
// follower is delivered quietly, and the receipts say who woke.
func TestProductOnlyNamesWake(t *testing.T) {
	ps := newProductServer(t).people(t)
	ps.register(t, "k3", "test:s-cyd", "cyd")
	level := rule.LevelMentions
	rec := ps.serve(req(t, http.MethodPost, "/api/subscriptions/follow", "key k3", "test:s-cyd", SubscriptionBody{
		Target: SubscriptionTarget{Kind: rule.TargetPath, Path: new(wire.WorkPath("/workspace"))}, Level: &level,
	}))
	if rec.Code >= 300 {
		t.Fatalf("follow: %d %s", rec.Code, rec.Body)
	}
	posted := postAs(t, ps.harness, "k2", "test:s-bob", postBody(rule.WakeNames, "ada"))
	rec = ps.serve(req(t, http.MethodGet, "/api/posts/"+strconv.FormatInt(int64(posted.Ref.ID), 10)+"/receipts", "key k2", "test:s-bob", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("receipts: %d %s", rec.Code, rec.Body)
	}
	woken := map[wire.Name]bool{}
	for _, r := range decode[ReceiptsAnswer](t, rec).Receipts {
		woken[r.Who.Name] = r.Woken
	}
	if len(woken) != 2 || !woken["ada"] || woken["cyd"] {
		t.Errorf("receipts %v, want ada woken and cyd delivered quietly", woken)
	}
}

// directTo is a root post to name's direct thread under wake.
func directTo(name wire.Name, wake rule.Wake) map[string]any {
	b := postBody(wake)
	b["target"] = map[string]any{"kind": rule.ThreadDirect, "name": name}
	return b
}

// waitAs is ada's events.wait over ctx, answered on the channel.
func waitAs(t *testing.T, h *harness, ctx context.Context, waitMS int64) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return waiting(h, req(t, http.MethodPost, "/api/events/wait", "key k1", "test:s-ada", map[string]any{"wait_ms": waitMS}).WithContext(ctx))
}

// Waits one after another over the product file with no change feed: an
// unread wake answers the first at once, a later one only after an ack
// or a restart.
func TestProductSequentialWaitsWakeOncePerAck(t *testing.T) {
	quiet := func(t *testing.T, ps *productServer) {
		postAs(t, ps.harness, "k2", "test:s-bob", postBody(rule.WakeNone))
	}
	loud := func(t *testing.T, ps *productServer) {
		postAs(t, ps.harness, "k2", "test:s-bob", postBody(rule.WakeNames, "ada"))
	}
	ack := func(t *testing.T, ps *productServer) {
		t.Helper()
		in := readInbox(t, ps.harness, "/api/inbox")
		if rec := ackAs(t, ps.harness, "key k1", "test:s-ada", in.Token); rec.Code != http.StatusNoContent {
			t.Fatalf("ack: %d %s", rec.Code, rec.Body)
		}
	}
	for _, waitMS := range []int64{1_000, 2_500} {
		inBubble(t, fmt.Sprintf("an unread wake answers at once, once until the next ack, for a %d ms wait", waitMS), func(t *testing.T) {
			ps := newProductServer(t).people(t)
			quiet(t, ps)
			loud(t, ps)
			if got := woken(t, waitAs(t, ps.harness, t.Context(), 30_000)); !got.Wake || got.Counts != (UnreadCounts{Wake: 1, Quiet: 1}) {
				t.Fatalf("first wait %+v, want a wake with 1 wake and 1 quiet unread", got)
			}
			loud(t, ps)
			if got := heldTo(t, waitAs(t, ps.harness, t.Context(), waitMS), waitMS); got.Wake || got.Counts.Wake != 2 {
				t.Errorf("a wait before the ack answered %+v, want no wake with 2 wake unread", got)
			}
		})
	}
	inBubble(t, "the first wait after a restart answers at once", func(t *testing.T) {
		ps := newProductServer(t).people(t)
		loud(t, ps)
		if got := woken(t, waitAs(t, ps.harness, t.Context(), 30_000)); !got.Wake {
			t.Fatalf("first wait %+v, want a wake", got)
		}
		ps.restart(t)
		if got := woken(t, waitAs(t, ps.harness, t.Context(), 30_000)); !got.Wake {
			t.Errorf("the first wait after a restart answered %+v, want a wake", got)
		}
	})
	for _, waitMS := range []int64{1_000, 2_500} {
		inBubble(t, fmt.Sprintf("a read covering every wake leaves the next %d ms wait held, a quiet delivery waking nothing", waitMS), func(t *testing.T) {
			ps := newProductServer(t).people(t)
			loud(t, ps)
			ack(t, ps)
			quiet(t, ps)
			if got := heldTo(t, waitAs(t, ps.harness, t.Context(), waitMS), waitMS); got.Wake || got.Counts != (UnreadCounts{Quiet: 1}) {
				t.Errorf("the wait answered %+v, want no wake with 1 quiet unread", got)
			}
			in := readInbox(t, ps.harness, "/api/inbox")
			if len(in.Items) != 1 || in.Items[0].Wake != rule.WakeNone {
				t.Errorf("the inbox listed %+v, want the quiet post waiting for the pull", in.Items)
			}
		})
	}
	inBubble(t, "an ack leaving a wake unread wakes the next wait", func(t *testing.T) {
		ps := newProductServer(t).people(t)
		loud(t, ps)
		loud(t, ps)
		if got := woken(t, waitAs(t, ps.harness, t.Context(), 30_000)); !got.Wake {
			t.Fatalf("first wait %+v, want a wake", got)
		}
		in := readInbox(t, ps.harness, "/api/inbox?limit=1")
		if rec := ackAs(t, ps.harness, "key k1", "test:s-ada", in.Token); rec.Code != http.StatusNoContent {
			t.Fatalf("ack: %d %s", rec.Code, rec.Body)
		}
		if got := woken(t, waitAs(t, ps.harness, t.Context(), 30_000)); !got.Wake || got.Counts != (UnreadCounts{Wake: 1}) {
			t.Errorf("after the ack the wait answered %+v, want a wake with 1 wake unread", got)
		}
	})
	t.Run("an agent not waiting reads everything at its next inbox call", func(t *testing.T) {
		ps := newProductServer(t).people(t)
		quiet(t, ps)
		loud(t, ps)
		if in := readInbox(t, ps.harness, "/api/inbox"); len(in.Items) != 2 || in.Total != 2 {
			t.Errorf("the inbox listed %d of %d, want both posts", len(in.Items), in.Total)
		}
	})
	inBubble(t, "a stop answers the held wait", func(t *testing.T) {
		ps := newProductServer(t)
		wakes := newWakes()
		ps.stores.Wakes = wakes
		ps.restart(t)
		ps.people(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := waitAs(t, ps.harness, ctx, 30_000)
		pending(t, done)
		ada := watchOf(t, wakes.watched)
		cancel()
		if got := woken(t, done); got.Wake {
			t.Errorf("a stopped wait answered %+v, want no wake", got)
		}
		wakes.mu.Lock()
		open := len(wakes.watches[ada])
		wakes.mu.Unlock()
		if open != 0 {
			t.Errorf("the stopped wait left %d watches open", open)
		}
	})
}

func takenOver(t *testing.T, rec *httptest.ResponseRecorder) bool {
	t.Helper()
	return rec.Code == http.StatusNotFound && envelope(t, rec).Code == codeNotFound
}

// A take-over ends the old session's held wait at its next read, so the
// wake it would have taken is the new session's: the old wait
// answers not_found and the new session's wait wakes at once.
func TestProductATakeOverEndsTheOldSessionsWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ps := newProductServer(t)
		wakes := newWakes()
		ps.stores.Wakes = wakes
		ps.restart(t)
		ps.people(t)
		old := waitAs(t, ps.harness, t.Context(), 30_000)
		// The take-over comes after the wait's first read, so the wake's
		// read is the one that meets the ended binding.
		pending(t, old)
		ada := watchOf(t, wakes.watched)
		body := map[string]any{"name": "ada", "take_over": true}
		if rec := ps.serve(req(t, http.MethodPost, "/api/register", "key k1", "test:s-ada2", body)); rec.Code >= 300 {
			t.Fatalf("take-over: %d %s", rec.Code, rec.Body)
		}
		postAs(t, ps.harness, "k2", "test:s-bob", postBody(rule.WakeNames, "ada"))
		wakes.wake(ada)
		if rec := answered(t, old); !takenOver(t, rec) {
			t.Errorf("the taken-over session's wait answered %d %s, want 404 not_found", rec.Code, rec.Body)
		}
		next := waiting(ps.harness, req(t, http.MethodPost, "/api/events/wait", "key k1", "test:s-ada2", map[string]any{"wait_ms": 30_000}))
		if got := woken(t, next); !got.Wake {
			t.Errorf("the new session's wait answered %+v, want a wake at once", got)
		}
	})
}

// A wake the old session's wait took and never acked does not hold back
// the session that takes the identity over.
func TestProductATakeOverIsWokenByAWakeTheOldSessionTook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ps := newProductServer(t).people(t)
		postAs(t, ps.harness, "k2", "test:s-bob", postBody(rule.WakeNames, "ada"))
		if got := woken(t, waitAs(t, ps.harness, t.Context(), 30_000)); !got.Wake {
			t.Fatalf("the old session's wait answered %+v, want a wake", got)
		}
		body := map[string]any{"name": "ada", "take_over": true}
		if rec := ps.serve(req(t, http.MethodPost, "/api/register", "key k1", "test:s-ada2", body)); rec.Code >= 300 {
			t.Fatalf("take-over: %d %s", rec.Code, rec.Body)
		}
		next := waiting(ps.harness, req(t, http.MethodPost, "/api/events/wait", "key k1", "test:s-ada2", map[string]any{"wait_ms": 2_000}))
		if got := woken(t, next); !got.Wake {
			t.Errorf("the new session's wait answered %+v, want a wake at once", got)
		}
	})
}

// After a plain wait took the wake, a later wait of the same binding
// naming Grelot-Self does not wake again before an ack.
func TestProductALaterSelfWaitDoesNotWakeAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ps := newProductServer(t).people(t)
		postAs(t, ps.harness, "k2", "test:s-bob", postBody(rule.WakeNames, "ada"))
		if got := woken(t, waitAs(t, ps.harness, t.Context(), 30_000)); !got.Wake {
			t.Fatalf("the first wait answered %+v, want a wake", got)
		}
		for _, waitMS := range []int64{1_000, 2_500} {
			self := req(t, http.MethodPost, "/api/events/wait", "key k1", "test:s-ada", map[string]any{"wait_ms": waitMS})
			self.Header.Set(wire.HeaderSelf, wire.SelfOn)
			if got := heldTo(t, waiting(ps.harness, self), waitMS); got.Wake {
				t.Errorf("a %d ms wait naming Grelot-Self answered %+v, want no second wake before an ack", waitMS, got)
			}
		}
	})
}

// A held wait whose session is taken over, with no wake to read again
// on, answers not_found at its deadline, never the counts it read under
// the ended binding.
func TestProductATakenOverWaitAnswersNotFoundAtItsDeadline(t *testing.T) {
	for _, waitMS := range []int64{1_500, 3_000} {
		inBubble(t, fmt.Sprintf("%d ms", waitMS), func(t *testing.T) {
			ps := newProductServer(t).people(t)
			old := waitAs(t, ps.harness, t.Context(), waitMS)
			pending(t, old)
			time.Sleep(500 * time.Millisecond)
			body := map[string]any{"name": "ada", "take_over": true}
			if rec := ps.serve(req(t, http.MethodPost, "/api/register", "key k1", "test:s-ada2", body)); rec.Code >= 300 {
				t.Fatalf("take-over: %d %s", rec.Code, rec.Body)
			}
			if rec := atDeadline(t, old, waitMS-500); !takenOver(t, rec) {
				t.Errorf("the wait taken over 500 ms in answered %d %s at its deadline, want 404 not_found", rec.Code, rec.Body)
			}
		})
	}
}

// The statistics count a direct post for its two sides and @user, not
// for an unrelated agent: the caller reaches the store's scan.
func TestProductStatsCountADirectPostForItsReaders(t *testing.T) {
	ps := newProductServer(t).people(t)
	ps.register(t, "k3", "test:s-cyd", "cyd")
	postAs(t, ps.harness, "k2", "test:s-bob", directTo("ada", rule.WakeNone))
	for _, c := range []struct {
		principal, session string
		want               float64
	}{{"key k1", "test:s-ada", 1}, {"key k2", "test:s-bob", 1}, {"session s1", "", 1}, {"key k3", "test:s-cyd", 0}} {
		rec := ps.serve(req(t, http.MethodGet, "/api/stats?days=2", c.principal, c.session, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: stats answered %d %s", c.principal, rec.Code, rec.Body)
		}
		var n float64
		for _, s := range decode[StatsAnswer](t, rec).Posts.Series {
			for _, v := range s.Values {
				if s.Key == string(rule.ThreadDirect) && v != nil {
					n += *v
				}
			}
		}
		if n != c.want {
			t.Errorf("%s counts %v direct posts, want %v", c.principal, n, c.want)
		}
	}
}

// A conversation's other side is read by id at its current name;
// a retired side is its tombstone's name, no longer registered.
func TestProductConversationWithARetiredSide(t *testing.T) {
	ps := newProductServer(t).people(t)
	postAs(t, ps.harness, "k2", "test:s-bob", directTo("ada", rule.WakeNone))
	if rec := ps.serve(req(t, http.MethodDelete, "/api/me", "key k2", "test:s-bob", nil)); rec.Code >= 300 {
		t.Fatalf("bye: %d %s", rec.Code, rec.Body)
	}
	rec := ps.serve(req(t, http.MethodGet, "/api/conversations", "key k1", "test:s-ada", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("conversations: %d %s", rec.Code, rec.Body)
	}
	got := decode[httpwire.List[ConversationRow]](t, rec).Items
	if len(got) != 1 || got[0].Thread.Direct == nil || got[0].Thread.Direct.Name != "bob" || got[0].Thread.Direct.Registered ||
		got[0].Last.Sender.Registered || got[0].Unread != 1 {
		t.Errorf("conversations %+v, want the direct thread with bob retired and 1 unread", got)
	}
}

// A closed file answers store_unavailable, retryable with Retry-After.
func TestProductClosedStoreIsUnavailable(t *testing.T) {
	ps := newProductServer(t).people(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := ps.file.Close(ctx); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*http.Request{
		req(t, http.MethodGet, "/api/inbox", "key k1", "test:s-ada", nil),
		req(t, http.MethodPost, "/api/register", "key k3", "test:s-cyd", map[string]any{"name": "cyd"}),
		req(t, http.MethodGet, "/api/me", "key k1", "test:s-ada", nil),
		req(t, http.MethodPost, "/api/events/wait", "key k1", "test:s-ada", map[string]any{"wait_ms": 1000}),
	} {
		rec := ps.serve(r)
		if env := envelope(t, rec); rec.Code != http.StatusServiceUnavailable || env.Code != codeUnavailable || rec.Header().Get("Retry-After") == "" {
			t.Errorf("%s %s answered %d %s Retry-After %q, want 503 store_unavailable with Retry-After", r.Method, r.URL.Path, rec.Code, env.Code, rec.Header().Get("Retry-After"))
		}
	}
	// Each of those rows declares store_unavailable as a code that ran
	// nothing, so a client may resend the call.
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Codes map[string]struct {
					NoEffect bool `json:"no_effect"`
				} `json:"x-error-codes"`
			} `json:"responses"`
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(docs.OpenAPI, &doc); err != nil {
		t.Fatal(err)
	}
	noEffect := map[string]bool{}
	for _, ops := range doc.Paths {
		for _, op := range ops {
			for _, r := range op.Responses {
				if c, ok := r.Codes[string(codeUnavailable)]; ok && c.NoEffect {
					noEffect[op.OperationID] = true
				}
			}
		}
	}
	for _, row := range []string{"inbox.list", "identities.register", "me.get", "events.wait"} {
		if !noEffect[row] {
			t.Errorf("%s declares no store_unavailable with no_effect", row)
		}
	}
}

// The delegate gate: while ada's session holds a delegate link, a call
// naming neither Grelot-As nor Grelot-Self is refused naming the handle.
func TestProductDelegateGate(t *testing.T) {
	ps := newProductServer(t).people(t)
	rec := ps.serve(req(t, http.MethodPost, "/api/delegates", "key k1", "test:s-ada", map[string]any{"label": "review", "ttl_ms": 600_000}))
	if !servesDelegateLinks {
		// This build serves no delegate links, so no retry can
		// succeed and the refusal names no Retry-After.
		if env := envelope(t, rec); rec.Code != http.StatusServiceUnavailable || env.Code != "leases_pending" || rec.Header().Get("Retry-After") != "" {
			t.Errorf("a grant answered %d %s Retry-After %q, want 503 leases_pending with none", rec.Code, env.Code, rec.Header().Get("Retry-After"))
		}
		return
	}
	if rec.Code != http.StatusCreated {
		t.Fatalf("grant: %d %s", rec.Code, rec.Body)
	}
	rec = ps.serve(req(t, http.MethodGet, "/api/inbox", "key k1", "test:s-ada", nil))
	env := envelope(t, rec)
	if rec.Code != http.StatusConflict || env.Code != "identity_has_delegates" || !strings.Contains(env.Message, "@ada/review") ||
		!strings.Contains(env.Message, "grelot as") || !strings.Contains(env.Message, "--self") {
		t.Errorf("a call naming neither answered %d %s %q, want 409 identity_has_delegates naming @ada/review, grelot as and --self", rec.Code, env.Code, env.Message)
	}
	self := req(t, http.MethodGet, "/api/inbox", "key k1", "test:s-ada", nil)
	self.Header.Set(wire.HeaderSelf, wire.SelfOn)
	if rec := ps.serve(self); rec.Code != http.StatusOK {
		t.Errorf("a call with Grelot-Self answered %d %s, want 200", rec.Code, rec.Body)
	}
	if rec := ps.serve(req(t, http.MethodGet, "/api/inbox", "key k2", "test:s-bob", nil)); rec.Code != http.StatusOK {
		t.Errorf("another identity's call answered %d %s, want 200", rec.Code, rec.Body)
	}
}

// A delegate's rename is refused naming name: its name is its handle.
func TestProductADelegateKeepsItsHandle(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestProductDelegateGate checks the refusal")
	}
	ps := newProductServer(t).people(t)
	link := decode[DelegateAnswer](t, ps.serve(req(t, http.MethodPost, "/api/delegates", "key k1", "test:s-ada", map[string]any{"label": "review", "ttl_ms": 600_000}))).Link
	if rec := ps.serve(req(t, http.MethodPost, "/api/register", "key k1", "test:s-sub", map[string]any{"delegate": link})); rec.Code != http.StatusCreated {
		t.Fatalf("the link's spend answered %d %s, want 201", rec.Code, rec.Body)
	}
	rec := ps.serve(req(t, http.MethodPost, "/api/me/update", "key k1", "test:s-sub", map[string]any{"name": "bob"}))
	if env := envelope(t, rec); rec.Code != http.StatusBadRequest || env.Code != codeInvalidBody || !hasField(env, "name", errcode.FieldEnum) {
		t.Errorf("a delegate's rename answered %d %+v, want 400 invalid_body naming name", rec.Code, env)
	}
	rec = ps.serve(req(t, http.MethodPost, "/api/me/update", "key k1", "test:s-sub", map[string]any{"name": "ada/review", "ttl_ms": 300_000}))
	if row := decode[IdentityRow](t, rec); rec.Code != http.StatusOK || row.Name != "ada/review" {
		t.Errorf("a renewal sending the delegate's own handle answered %d %+v, want 200 as ada/review", rec.Code, row)
	}
}

// A delegate acting from its own session and through its parent's
// Grelot-As holds two bindings, so a wake one wait takes leaves the other
// wait's wake to it, both before any ack.
func TestProductADelegatesTwoBindingsWakeApart(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestProductDelegateGate checks the refusal")
	}
	synctest.Test(t, func(t *testing.T) {
		ps := newProductServer(t).people(t)
		link := decode[DelegateAnswer](t, ps.serve(req(t, http.MethodPost, "/api/delegates", "key k1", "test:s-ada", map[string]any{"label": "review", "ttl_ms": 600_000}))).Link
		if rec := ps.serve(req(t, http.MethodPost, "/api/register", "key k1", "test:s-sub", map[string]any{"delegate": link})); rec.Code != http.StatusCreated {
			t.Fatalf("the link's spend answered %d %s, want 201", rec.Code, rec.Body)
		}
		sent := postAs(t, ps.harness, "k2", "test:s-bob", postBody(rule.WakeNames, "ada/review"))
		as := func(r *http.Request, as string) *http.Request {
			if as != "" {
				r.Header.Set(wire.HeaderAs, as)
			}
			return r
		}
		wait := func(session, handle string, waitMS int64) <-chan *httptest.ResponseRecorder {
			return waiting(ps.harness, as(req(t, http.MethodPost, "/api/events/wait", "key k1", session, map[string]any{"wait_ms": waitMS}), handle))
		}
		if got := woken(t, wait("test:s-sub", "", 30_000)); !got.Wake {
			t.Fatalf("the delegate's own wait answered %+v, want a wake", got)
		}
		if got := woken(t, wait("test:s-ada", "ada/review", 30_000)); !got.Wake {
			t.Errorf("the parent's Grelot-As wait answered %+v after the own wait's wake, want its own wake", got)
		}
		for _, b := range []struct{ session, as string }{{"test:s-sub", ""}, {"test:s-ada", "ada/review"}} {
			for _, waitMS := range []int64{1_000, 2_500} {
				if got := heldTo(t, wait(b.session, b.as, waitMS), waitMS); got.Wake || got.Counts.Wake != 1 {
					t.Errorf("a later %d ms wait of %s%s before the ack answered %+v, want it held with the one unread wake", waitMS, b.session, b.as, got)
				}
			}
		}
		// The post's path is outside the delegate's paths, so it reaches the
		// parent only.
		direct := postBody(rule.WakeNames, "ada")
		direct["target"] = map[string]any{"kind": "path", "path": "/workspace/y"}
		own := postAs(t, ps.harness, "k2", "test:s-bob", direct)
		for _, r := range []ids.MessageRef{sent.Ref, own.Ref} {
			if r.Kind != ids.MessagePost || r.ID < 1 || r.ID > wire.MaxID {
				t.Fatalf("a post answered ref %v, want a post id 1 to %d", r, int64(wire.MaxID))
			}
		}
		if sent.Ref == own.Ref {
			t.Fatalf("the two posts answered the same ref %v, want two", sent.Ref)
		}
		parent := ps.serve(req(t, http.MethodGet, "/api/inbox", "key k1", "test:s-ada", nil))
		if parent.Code != http.StatusOK {
			t.Fatalf("the parent's inbox answered %d %s", parent.Code, parent.Body)
		}
		page := decode[InboxPage](t, parent)
		refs := make([]ids.MessageRef, len(page.Items))
		for i := range page.Items {
			refs[i] = page.Items[i].Ref
		}
		if !slices.Contains(refs, sent.Ref) || !slices.Contains(refs, own.Ref) || len(refs) != 2 {
			t.Fatalf("the parent's inbox holds %v, want the delegate's post %v and its own %v", refs, sent.Ref, own.Ref)
		}
		rec := ps.serve(as(req(t, http.MethodGet, "/api/inbox", "key k1", "test:s-sub", nil), "ada/review"))
		if page := decode[InboxPage](t, rec); rec.Code != http.StatusOK || len(page.Items) != 1 || page.Items[0].Ref != sent.Ref {
			t.Errorf("the delegate naming itself answered %d %s, want 200 with its delivery %v", rec.Code, rec.Body, sent.Ref)
		}
		rec = ps.serve(as(req(t, http.MethodGet, "/api/inbox", "key k1", "test:s-sub", nil), "ada/nobody"))
		if rec.Code != http.StatusNotFound || envelope(t, rec).Code != codeNotFound {
			t.Errorf("the delegate naming a handle nobody holds answered %d %s, want 404 not_found", rec.Code, rec.Body)
		}
		second := decode[DelegateAnswer](t, ps.serve(req(t, http.MethodPost, "/api/delegates", "key k1", "test:s-ada", map[string]any{"label": "other", "ttl_ms": 600_000}))).Link
		if rec := ps.serve(req(t, http.MethodPost, "/api/register", "key k1", "test:s-other", map[string]any{"delegate": second})); rec.Code != http.StatusCreated {
			t.Fatalf("the second link's spend answered %d %s, want 201", rec.Code, rec.Body)
		}
		third := postAs(t, ps.harness, "k2", "test:s-bob", postBody(rule.WakeNone))
		rec = ps.serve(as(req(t, http.MethodGet, "/api/inbox", "key k1", "test:s-ada", nil), "ada/other"))
		if page := decode[InboxPage](t, rec); rec.Code != http.StatusOK || len(page.Items) != 1 || page.Items[0].Ref != third.Ref {
			t.Errorf("the parent naming its second delegate answered %d %s, want 200 with that delegate's one delivery %v", rec.Code, rec.Body, third.Ref)
		}
		rec = ps.serve(as(req(t, http.MethodGet, "/api/inbox", "key k1", "test:s-sub", nil), "ada/other"))
		if rec.Code != http.StatusNotFound || envelope(t, rec).Code != codeNotFound {
			t.Errorf("the delegate naming its live sibling on the same key answered %d %s, want 404 not_found", rec.Code, rec.Body)
		}
	})
}

// A handle is a delegate's own name: a rename onto one is refused naming
// name, and a name outside both grammars is refused as a pattern.
func TestProductNoRenameTakesAHandle(t *testing.T) {
	ps := newProductServer(t).people(t)
	rec := ps.serve(req(t, http.MethodPost, "/api/me/update", "key k1", "test:s-ada", map[string]any{"name": "ada/review"}))
	if env := envelope(t, rec); rec.Code != http.StatusBadRequest || env.Code != codeInvalidBody || !hasField(env, "name", errcode.FieldEnum) {
		t.Errorf("a rename onto a handle answered %d %+v, want 400 invalid_body naming name", rec.Code, env)
	}
	for _, name := range []string{"ada/", "/review", "ada/review/x", "Ada/review"} {
		rec := ps.serve(req(t, http.MethodPost, "/api/me/update", "key k1", "test:s-ada", map[string]any{"name": name}))
		if env := envelope(t, rec); rec.Code != http.StatusBadRequest || env.Code != codeInvalidBody || !hasField(env, "name", errcode.FieldPattern) {
			t.Errorf("a rename to %q answered %d %+v, want 400 invalid_body naming name's pattern", name, rec.Code, env)
		}
	}
}

// A task takes its largest legal create, a draft with every member at its
// bound (a post's body bound, a full title and path, a project, the latest
// revisit), and its largest update, every ref at its full length too, with
// every byte JSON-escaped (Go escapes < and > as \u003c and \u003e); one
// byte more of body is refused naming body.
func TestProductTaskTakesItsLargestRequest(t *testing.T) {
	ps := newProductServer(t).people(t)
	full := strings.Repeat("<", wire.MaxPostBytes)
	title := strings.Repeat("<", wire.MaxTitleBytes)
	path := fullPaths(1, "t")[0]
	project := decode[ProjectRow](t, ps.call(t, asAda, http.MethodPost, "/api/projects", map[string]any{"name": "notes", "paths": []string{path}}))
	create := map[string]any{"title": title, "path": path, "body": full, "project": project.ID, "state": "draft", "revisit": latest}
	rec := ps.call(t, asAda, http.MethodPost, "/api/tasks", create)
	if rec.Code != http.StatusCreated {
		t.Fatalf("the largest create answered %d %.200s, want 201", rec.Code, rec.Body)
	}
	row := decode[TaskRow](t, rec)
	if row.Body != full || row.Title != title || row.Revisit == nil || !row.Revisit.Equal(latest) {
		t.Errorf("the create stored a %d-byte body, a %d-byte title and revisit %v; want %d, %d and %v", len(row.Body), len(row.Title), row.Revisit, len(full), len(title), latest)
	}
	over := map[string]any{"title": "notes", "path": "/workspace/x", "body": full + "<"}
	if env := envelope(t, ps.call(t, asAda, http.MethodPost, "/api/tasks", over)); env.Code != codeInvalidBody || !hasField(env, "body", errcode.FieldRange) {
		t.Errorf("a create body past the bound answered %+v, want invalid_body naming body", env)
	}
	refs := make([]string, 16)
	for i := range refs {
		refs[i] = strings.Repeat(">", wire.MaxPathBytes-3) + fmt.Sprintf("%03d", i)
	}
	body := full[1:] + ">"
	rec = ps.update(t, asAda, taskURL(row.ID, "update"), row.Tag, map[string]any{"title": title, "body": body, "refs": refs, "revisit": latest})
	if rec.Code != http.StatusOK {
		t.Fatalf("an update of a %d-byte body and %d full refs answered %d %.200s, want 200", len(body), len(refs), rec.Code, rec.Body)
	}
	got := decode[TaskRow](t, rec)
	if got.Body != body || !slices.Equal(got.Refs, refs) {
		t.Errorf("the update stored a %d-byte body and %d refs, want the %d-byte body and %d refs sent", len(got.Body), len(got.Refs), len(body), len(refs))
	}
	refs17 := append(slices.Clone(refs), "/seventeenth")
	if env := envelope(t, ps.update(t, asAda, taskURL(row.ID, "update"), got.Tag, map[string]any{"refs": refs17})); env.Code != codeInvalidBody || !hasField(env, "refs", errcode.FieldRange) {
		t.Errorf("17 refs answered %+v, want invalid_body naming refs", env)
	}
	over = map[string]any{"body": full + ">"}
	if env := envelope(t, ps.update(t, asAda, taskURL(row.ID, "update"), got.Tag, over)); env.Code != codeInvalidBody || !hasField(env, "body", errcode.FieldRange) {
		t.Errorf("an update body past the bound answered %+v, want invalid_body naming body", env)
	}
}
