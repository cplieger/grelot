//go:build !windows

package store

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/wire"
)

// owner is the caller a session or owner key reads as.
var owner = Caller{User: true}

func mustAgent(t *testing.T, s *Store, c Caller, name string) Peer {
	t.Helper()
	p, err := s.Agent(t.Context(), c, name)
	if err != nil {
		t.Fatalf("Agent(%+v, %s): %v", c, name, err)
	}
	return p
}

// whoItem is the item Who lists for name, failing the test when it lists none.
func whoItem(t *testing.T, s *Store, c Caller, name string) Peer {
	t.Helper()
	ps, err := items(s.Who(t.Context(), c, &WhoQuery{All: true}))
	if err != nil {
		t.Fatalf("Who(%+v): %v", c, err)
	}
	for i := range ps {
		if ps[i].Name == name {
			return ps[i]
		}
	}
	t.Fatalf("Who(%+v) lists no %s", c, name)
	return Peer{}
}

func listedNames(ps []Peer) []string {
	out := make([]string, 0, len(ps))
	for i := range ps {
		out = append(out, ps[i].Name)
	}
	return out
}

// samePeer reports the first member a and b differ on, "" when none does.
func samePeer(a, b *Peer) string {
	switch {
	case a.Name != b.Name || a.State != b.State || a.Provider != b.Provider || a.Host != b.Host:
		return "card"
	case !a.RegisteredAt.Equal(b.RegisteredAt) || !a.DormantSince.Equal(b.DormantSince) || !a.Expires.Equal(b.Expires):
		return "instants"
	case a.Relation != b.Relation:
		return "relation"
	case !slices.Equal(a.Paths, b.Paths) || !slices.Equal(a.Follows, b.Follows):
		return "paths"
	case !slices.Equal(a.Reservations, b.Reservations) || !slices.Equal(a.Queued, b.Queued):
		return "reservations"
	case !slices.Equal(listedNames(a.Delegates), listedNames(b.Delegates)):
		return "delegates"
	}
	return ""
}

// wantField fails unless err is an invalid refusal naming field with code.
func wantField(t *testing.T, err error, field string, code wire.FieldCode) {
	t.Helper()
	var se *Error
	if !errors.As(err, &se) || se.Kind != KindInvalid {
		t.Fatalf("err %v, want an invalid refusal of %s", err, field)
	}
	if se.Field == nil {
		t.Errorf("no field error, want {%s %s}", field, code)
	} else if se.Field.Field != field || se.Field.Code != code {
		t.Errorf("field error {%s %s}, want {%s %s}", se.Field.Field, se.Field.Code, field, code)
	}
}

// agentFixture has alpha hold a grant on pathWeb, wait behind bravo on
// pathAPI and run a live delegate.
func agentFixture(t *testing.T) (s *Store, review Identity) {
	t.Helper()
	s, _, _ = openIdentityStore(t)
	regAt(t, s, "alpha", pathWeb)
	regAt(t, s, "bravo", "/workspace/bravo")
	mustReserve(t, s, reserving("bravo", pathAPI, time.Hour))
	mustQueue(t, s, reserving("alpha", pathAPI, time.Hour))
	mustReserve(t, s, reserving("alpha", pathWeb, time.Hour))
	review = scopedDelegate(t, s, "alpha", "review", nil)
	return s, review
}

func TestAgent_isWhosItemForThatName(t *testing.T) {
	s, review := agentFixture(t)
	for _, c := range []struct {
		name   string
		caller Caller
	}{{"owner", owner}, {"agent", Caller{Session: sess("bravo")}}} {
		t.Run(c.name, func(t *testing.T) {
			got := mustAgent(t, s, c.caller, "alpha")
			want := whoItem(t, s, c.caller, "alpha")
			if d := samePeer(&got, &want); d != "" {
				t.Errorf("Agent and Who's item differ on %s: %+v, want %+v", d, got, want)
			}
			if !slices.Equal(listedNames(got.Delegates), []string{review.Name}) {
				t.Errorf("delegates %q, want %s nested", listedNames(got.Delegates), review.Name)
			}
		})
	}
}

func TestAgent_carriesTheCardReservationsAndQueue(t *testing.T) {
	s, _ := agentFixture(t)
	a := mustAgent(t, s, owner, "alpha")
	if a.Name != "alpha" || a.State != stateLive || a.Host != "host-a/app" || a.Provider != "kiro-cli" || !slices.Equal(a.Paths, []string{pathWeb}) {
		t.Errorf("card %+v, want alpha live on host-a/app through kiro-cli, working on %s", a.Identity, pathWeb)
	}
	if a.RegisteredAt.IsZero() {
		t.Error("no registered_at")
	}
	if a.Relation != relationUnknown {
		t.Errorf("relation %q for the owner, want unknown", a.Relation)
	}
	if len(a.Reservations) != 1 || a.Reservations[0].Path != pathWeb {
		t.Errorf("held %+v, want the grant on %s", a.Reservations, pathWeb)
	}
	if want := []PeerQueued{{Path: pathAPI, Place: 1}}; !slices.Equal(a.Queued, want) {
		t.Errorf("queued %+v, want %+v", a.Queued, want)
	}
}

func TestAgent_aDormantAgentReadsDormantWithNoDelegates(t *testing.T) {
	s, clk, _ := openIdentityStore(t)
	regAt(t, s, "alpha")
	scopedDelegate(t, s, "alpha", "review", nil)
	clk.advance(7 * time.Hour)

	a := mustAgent(t, s, owner, "alpha")
	if a.State != stateDormant || a.DormantSince.IsZero() || len(a.Delegates) != 0 {
		t.Errorf("state %s since %v, delegates %q, want dormant with a since and none", a.State, a.DormantSince, listedNames(a.Delegates))
	}
	if want := whoItem(t, s, owner, "alpha"); samePeer(&a, &want) != "" {
		t.Errorf("Agent %+v, want Who's dormant item %+v", a, want)
	}
}

func TestAgent_readsADelegateAsItsOwnAgent(t *testing.T) {
	s, review := agentFixture(t)
	for _, c := range []struct {
		name   string
		caller Caller
	}{{"owner", owner}, {"agent", Caller{Session: sess("bravo")}}} {
		t.Run(c.name, func(t *testing.T) {
			got := mustAgent(t, s, c.caller, review.Name)
			nested := whoItem(t, s, c.caller, "alpha").Delegates
			if len(nested) != 1 {
				t.Fatalf("alpha's delegates %q, want %s alone", listedNames(nested), review.Name)
			}
			if d := samePeer(&got, &nested[0]); d != "" {
				t.Errorf("Agent and the nested delegate differ on %s: %+v, want %+v", d, got, nested[0])
			}
			if got.State != stateLive || len(got.Delegates) != 0 {
				t.Errorf("state %s, delegates %q, want live with none nested", got.State, listedNames(got.Delegates))
			}
		})
	}
}

func TestAgent_userAndAnUnknownNameAreNotFound(t *testing.T) {
	s, _ := agentFixture(t)
	for _, name := range []string{"nobody", userName} {
		_, err := s.Agent(t.Context(), owner, name)
		wantRefusal(t, err, KindNotFound, "", "no agent called @"+name)
		var se *Error
		if errors.As(err, &se) && se.Reason != wire.ReasonAgent {
			t.Errorf("%s: reason %q, want %q", name, se.Reason, wire.ReasonAgent)
		}
	}
}

// historyFixture has alpha send, receive and announce-receive, a minute
// apart: d1 to bravo, d2 from bravo, a1 from charlie, p1 on a path.
func historyFixture(t *testing.T) (*Store, *clock) {
	t.Helper()
	s, clk, _ := openIdentityStore(t)
	alpha := regAt(t, s, "alpha", "/workspace/alpha")
	regAt(t, s, "bravo", "/workspace/bravo")
	regAt(t, s, "charlie", "/workspace/charlie")
	for _, p := range []struct {
		from    string
		to      Target
		subject string
	}{
		{"alpha", Target{Agent: "bravo"}, "d1"},
		{"bravo", Target{Agent: "alpha"}, "d2"},
		{"charlie", Target{Announce: true}, "a1"},
		{"alpha", Target{Path: pathMarotte}, "p1"},
		{"bravo", Target{Agent: "charlie"}, "not alpha's"},
	} {
		say(t, s, p.from, p.to, p.subject)
		clk.advance(time.Minute)
	}
	keepAlive(t, s, alpha.ID)
	return s, clk
}

func ownerHistory(t *testing.T, s *Store, q HistoryQuery) HistoryPage {
	t.Helper()
	h, err := s.History(t.Context(), owner, &q)
	if err != nil {
		t.Fatalf("History(owner, %+v): %v", q, err)
	}
	return h
}

func TestHistory_theOwnerReadsWhatTheNamedAgentSentOrReceived(t *testing.T) {
	s, _ := historyFixture(t)
	h := ownerHistory(t, s, HistoryQuery{From: "alpha"})
	wantSubjects(t, "alpha's history", subjects(h.Items), "d1", "d2", "a1", "p1")
	var convs []string
	for i := range h.Items {
		convs = append(convs, threadOf(&h.Items[i].Conversation))
	}
	if want := []string{directThread("alpha", "bravo"), directThread("alpha", "bravo"), announceThread, pathThread(pathMarotte)}; !slices.Equal(convs, want) {
		t.Errorf("conversations %q, want %q", convs, want)
	}
	for i := range h.Items {
		e := &h.Items[i]
		if e.Read == nil || e.Relation != relationUnknown || e.Seq != 0 || e.Via != "" || e.Wake || e.FromUser {
			t.Errorf("%s: read %+v relation %q seq %d via %q wake %v from user %v, want a read count, unknown, and no mailbox members",
				e.Subject, e.Read, e.Relation, e.Seq, e.Via, e.Wake, e.FromUser)
		}
	}
	if h.Total != 4 {
		t.Errorf("total %d, want 4", h.Total)
	}
}

func TestHistory_theOwnersReadHasNoDayWindow(t *testing.T) {
	s, clk := historyFixture(t)
	clk.advance(25 * time.Hour)
	h := ownerHistory(t, s, HistoryQuery{From: "alpha"})
	wantSubjects(t, "alpha's history 25 hours on", subjects(h.Items), "d1", "d2", "a1", "p1")
	if h.Since != nil {
		t.Errorf("since %v, want no lower bound", h.Since)
	}
}

func TestHistory_theOwnerPagesBackInTime(t *testing.T) {
	s, _ := historyFixture(t)
	first := ownerHistory(t, s, HistoryQuery{From: "alpha", Limit: 3})
	wantSubjects(t, "first page", subjects(first.Items), "d2", "a1", "p1")
	if !first.More || first.Total != 4 {
		t.Fatalf("first page more %v total %d, want more and 4", first.More, first.Total)
	}
	second := ownerHistory(t, s, HistoryQuery{From: "alpha", Limit: 3, Before: first.Items[0].Key()})
	wantSubjects(t, "second page", subjects(second.Items), "d1")
	if second.More {
		t.Error("the oldest page says more")
	}
}

func TestHistory_theOwnerSeesUsersPostsAsTheUsers(t *testing.T) {
	s, _, _ := openIdentityStore(t)
	regAt(t, s, "alpha")
	p := userPosting(Target{Agent: "alpha"})
	p.Subject = "from the user"
	mustPost(t, s, p)
	h := ownerHistory(t, s, HistoryQuery{From: "alpha"})
	if len(h.Items) != 1 || !h.Items[0].FromUser || h.Items[0].From != userName {
		t.Errorf("history %+v, want @user's post marked as the user's", h.Items)
	}
}

func TestHistory_theOwnerReadsADelegatesMailAsItsOwn(t *testing.T) {
	s, _, _ := openIdentityStore(t)
	regAt(t, s, "alpha")
	regAt(t, s, "bravo")
	review := scopedDelegate(t, s, "alpha", "review", func(g *Grant) { g.AllowAgents = []string{"bravo"} })
	p := asPost("alpha", review.Name, Target{Agent: "bravo"})
	p.Subject = "from review"
	mustPost(t, s, p)
	say(t, s, "bravo", Target{Agent: review.Name}, "for review")

	wantSubjects(t, "the delegate's history", subjects(ownerHistory(t, s, HistoryQuery{From: review.Name}).Items), "from review", "for review")
	wantSubjects(t, "the parent's history", subjects(ownerHistory(t, s, HistoryQuery{From: "alpha"}).Items))
}

func TestHistory_theOwnerMustNameAnAgentAndCannotReadAMailbox(t *testing.T) {
	s, _ := historyFixture(t)
	_, err := s.History(t.Context(), owner, &HistoryQuery{})
	wantField(t, err, "from", wire.FieldRequired)
	for _, c := range []struct {
		name  string
		q     HistoryQuery
		field string
	}{
		{"with", HistoryQuery{From: "alpha", With: "bravo"}, "with"},
		{"last_read", HistoryQuery{From: "alpha", LastRead: true}, "last_read"},
		{"from_me", HistoryQuery{FromMe: true}, "from"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := s.History(t.Context(), owner, &c.q)
			wantField(t, err, c.field, wire.FieldAgentOnly)
		})
	}
	_, err = s.History(t.Context(), owner, &HistoryQuery{From: "nobody"})
	wantRefusal(t, err, KindNotFound, "", "no agent called @nobody")
}

func TestHistory_anAgentReadsReadCountsOnItsOwnMailAlone(t *testing.T) {
	s, _, _ := pathFixture(t)
	h := mustHistory(t, s, sess("bravo"), HistoryQuery{Path: "/workspace"})
	for i := range h.Items {
		e := &h.Items[i]
		switch e.Subject {
		case "parent":
			if e.Read == nil || e.Read.Recipients != 2 {
				t.Errorf("bravo's own post read %+v, want a count of 2 recipients", e.Read)
			}
		case "sibling":
			if e.Read != nil {
				t.Errorf("a post bravo neither sent nor received carries read %+v", e.Read)
			}
		}
		if e.Conversation.ID == 0 {
			t.Errorf("%s carries no conversation", e.Subject)
		}
	}
}
