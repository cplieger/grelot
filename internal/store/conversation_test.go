//go:build !windows

package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/bolttable"
)

func mustConversations(t *testing.T, s *Store, q ConversationsQuery) ConversationPage {
	t.Helper()
	p, err := s.Conversations(t.Context(), q)
	if err != nil {
		t.Fatalf("Conversations(%+v): %v", q, err)
	}
	return p
}

func mustView(t *testing.T, s *Store, id uint64) Conversation {
	t.Helper()
	c, err := s.ConversationView(t.Context(), id)
	if err != nil {
		t.Fatalf("ConversationView(%d): %v", id, err)
	}
	return c
}

func mustPosts(t *testing.T, s *Store, id, before uint64, limit int) Listing[ConversationPost] {
	t.Helper()
	l, err := s.ConversationPosts(t.Context(), id, before, limit)
	if err != nil {
		t.Fatalf("ConversationPosts(%d, %d, %d): %v", id, before, limit, err)
	}
	return l
}

// threadOf is ct's kind, path and agents as "kind|path|agents".
func threadOf(ct *ConversationThread) string {
	return ct.Kind + "|" + ct.Path + "|" + strings.Join(ct.Agents, ",")
}

const announceThread = kindAnnounce + "||"

func pathThread(path string) string { return kindPath + "|" + path + "|" }

func directThread(a, b string) string { return kindDirect + "||" + a + "," + b }

func threads(p ConversationPage) []string {
	out := make([]string, 0, len(p.Rows))
	for i := range p.Rows {
		out = append(out, threadOf(&p.Rows[i].ConversationThread))
	}
	return out
}

func postSubjects(ps []ConversationPost) []string {
	out := make([]string, 0, len(ps))
	for i := range ps {
		out = append(out, ps[i].Subject)
	}
	return out
}

// rowFor is the row of thread id in p, failing the test when p has none.
func rowFor(t *testing.T, p ConversationPage, id uint64) ConversationSummary {
	t.Helper()
	for i := range p.Rows {
		if p.Rows[i].ID == id {
			return p.Rows[i]
		}
	}
	t.Fatalf("no row for thread %d in %q", id, threads(p))
	return ConversationSummary{}
}

// threeKinds posts an announcement, a path post and a direct post a minute
// apart; charlie works on the path.
func threeKinds(t *testing.T) (s *Store, clk *clock, announce, path, direct Posted) {
	t.Helper()
	s, clk, _ = openIdentityStore(t)
	regAt(t, s, "alpha", "/workspace/alpha")
	regAt(t, s, "bravo", "/workspace/bravo")
	regAt(t, s, "charlie", pathMarotte)
	announce = say(t, s, "alpha", Target{Announce: true}, "a1")
	clk.advance(time.Minute)
	path = say(t, s, "bravo", Target{Path: pathMarotte}, "p1")
	clk.advance(time.Minute)
	direct = say(t, s, "alpha", Target{Agent: "bravo"}, "d1")
	return s, clk, announce, path, direct
}

func TestConversations_newestActivityFirstUnderEachFilter(t *testing.T) {
	s, _, _, _, _ := threeKinds(t)
	for _, tc := range []struct {
		name string
		want []string
		show Show
	}{
		{"all", []string{directThread("alpha", "bravo"), pathThread(pathMarotte), announceThread}, ShowAll},
		{"threads", []string{pathThread(pathMarotte), announceThread}, ShowThreads},
		{"direct", []string{directThread("alpha", "bravo")}, ShowDirect},
	} {
		t.Run("show "+tc.name, func(t *testing.T) {
			p := mustConversations(t, s, ConversationsQuery{Show: tc.show})
			if got := threads(p); !slices.Equal(got, tc.want) {
				t.Errorf("threads %q, want %q", got, tc.want)
			}
			if p.Next != 0 {
				t.Errorf("next %d on the only page, want 0", p.Next)
			}
		})
	}
}

func TestConversations_rowsCarryKindLastPostAndParticipants(t *testing.T) {
	s, clk, announce, path, direct := threeKinds(t)
	p := mustConversations(t, s, ConversationsQuery{})
	for _, tc := range []struct {
		name         string
		thread       uint64
		kind, from   string
		subject      string
		at           time.Time
		participants int
		agents       []string
	}{
		// alpha sends; bravo and charlie receive; @user reads it in the UI.
		{"announce", announce.Thread, kindAnnounce, "alpha", "a1", testNow, 3, nil},
		{"path", path.Thread, kindPath, "bravo", "p1", testNow.Add(time.Minute), 2, nil},
		{"direct", direct.Thread, kindDirect, "alpha", "d1", clk.now(), 2, []string{"alpha", "bravo"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := rowFor(t, p, tc.thread)
			if row.Kind != tc.kind || row.Last.From != tc.from || row.Last.Subject != tc.subject || !row.Last.At.Equal(tc.at) {
				t.Errorf("row %+v, want kind %s, last %s from %s at %v", row, tc.kind, tc.subject, tc.from, tc.at)
			}
			if row.Participants != tc.participants {
				t.Errorf("participants %d, want %d", row.Participants, tc.participants)
			}
			if !slices.Equal(row.Agents, tc.agents) {
				t.Errorf("agents %q, want %q", row.Agents, tc.agents)
			}
		})
	}
	if row := rowFor(t, p, path.Thread); row.Path != pathMarotte {
		t.Errorf("path row's path %q, want %s", row.Path, pathMarotte)
	}
}

func TestConversations_previewIsTheBodysFirstLineCutAt200(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		truncated        bool
	}{
		{"first line", "first line\r\nsecond line", "first line", false},
		{"long line", strings.Repeat("é", 250), strings.Repeat("é", 200), true},
		{"exactly the cut", strings.Repeat("x", 200), strings.Repeat("x", 200), false},
		{"empty", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := openIdentityStore(t)
			regAt(t, s, "alpha")
			regAt(t, s, "bravo")
			p := posting(sess("alpha"), Target{Agent: "bravo"})
			p.Body = tc.body
			mustPost(t, s, p)
			rows := mustConversations(t, s, ConversationsQuery{}).Rows
			if len(rows) != 1 || rows[0].Last.Preview != tc.want || rows[0].Last.Truncated != tc.truncated {
				t.Errorf("rows %+v, want one with preview %q, truncated %v", rows, tc.want, tc.truncated)
			}
		})
	}
}

func TestConversations_pagesByLastActivityWithoutRepeats(t *testing.T) {
	s, clk, _, _, _ := threeKinds(t)
	clk.advance(time.Minute)
	say(t, s, "charlie", Target{Announce: true}, "a2")

	first := mustConversations(t, s, ConversationsQuery{Limit: 2})
	if got, want := threads(first), []string{announceThread, directThread("alpha", "bravo")}; !slices.Equal(got, want) {
		t.Fatalf("first page %q, want %q", got, want)
	}
	if first.Next == 0 {
		t.Fatal("first page has no next cursor, want one")
	}
	second := mustConversations(t, s, ConversationsQuery{Limit: 2, Before: first.Next, BeforeThread: first.NextThread})
	if got, want := threads(second), []string{pathThread(pathMarotte)}; !slices.Equal(got, want) {
		t.Errorf("second page %q, want %q", got, want)
	}
	if second.Next != 0 {
		t.Errorf("next %d on the last page, want 0", second.Next)
	}
}

// subpathReply is @user's post at pathMarotte answered a minute later by
// alpha, who works on pathWeb, in pathWeb's thread.
func subpathReply(t *testing.T) (s *Store, clk *clock, parent, child Posted) {
	t.Helper()
	s, clk, _ = openIdentityStore(t)
	regAt(t, s, "alpha", pathWeb)
	parent = mustPost(t, s, userPosting(Target{Path: pathMarotte}))
	clk.advance(time.Minute)
	child = say(t, s, "alpha", Target{Path: pathWeb}, "child")
	return s, clk, parent, child
}

func TestConversations_aPathRowSummarizesTheConversationItOpens(t *testing.T) {
	s, clk, parent, child := subpathReply(t)

	p := mustConversations(t, s, ConversationsQuery{})
	row := rowFor(t, p, parent.Thread)
	if row.Last.ID != child.Message || row.Last.From != "alpha" || !row.Last.At.Equal(clk.now()) {
		t.Errorf("parent row's last %+v, want alpha's subpath post %d, as opening it shows", row.Last, child.Message)
	}
	if row.Participants != 2 {
		t.Errorf("parent row's participants %d, want @user and alpha", row.Participants)
	}
	// The two rows share their newest post, so the newer thread leads.
	if got, want := threads(p), []string{pathThread(pathWeb), pathThread(pathMarotte)}; !slices.Equal(got, want) {
		t.Errorf("threads %q, want %q", got, want)
	}
}

func TestConversations_aPageBoundaryBetweenRowsSharingTheirNewestPost(t *testing.T) {
	s, clk, _ := openIdentityStore(t)
	regAt(t, s, "alpha", pathWeb)
	say(t, s, "alpha", Target{Announce: true}, "a1")
	clk.advance(time.Minute)
	mustPost(t, s, userPosting(Target{Path: pathMarotte}))
	clk.advance(time.Minute)
	say(t, s, "alpha", Target{Path: pathWeb}, "child")

	var got []string
	q := ConversationsQuery{Limit: 1}
	for range 4 {
		p := mustConversations(t, s, q)
		got = append(got, threads(p)...)
		if p.Next == 0 {
			break
		}
		q.Before, q.BeforeThread = p.Next, p.NextThread
	}
	if want := []string{pathThread(pathWeb), pathThread(pathMarotte), announceThread}; !slices.Equal(got, want) {
		t.Errorf("pages of one %q, want %q, none repeated or skipped", got, want)
	}
}

func TestConversations_countsEachFiltersRowsWhateverThePage(t *testing.T) {
	s, clk, _, _, _ := threeKinds(t)
	first := mustConversations(t, s, ConversationsQuery{Show: ShowThreads, Limit: 1})
	second := mustConversations(t, s, ConversationsQuery{Show: ShowThreads, Limit: 1, Before: first.Next, BeforeThread: first.NextThread})
	direct := mustConversations(t, s, ConversationsQuery{Show: ShowDirect})
	want := ConversationCounts{Threads: 2, Direct: 1}
	for name, p := range map[string]ConversationPage{"first threads page": first, "second threads page": second, "direct": direct} {
		if p.Counts != want {
			t.Errorf("%s counts %+v, want %+v", name, p.Counts, want)
		}
	}
	clk.advance(DefaultRetention)
	if got, want := mustConversations(t, s, ConversationsQuery{}).Counts, (ConversationCounts{Threads: 1}); got != want {
		t.Errorf("counts %+v after the retention, want %+v: the announcement alone lives on", got, want)
	}
}

func TestConversations_expiredThreadsLeaveTheList(t *testing.T) {
	s, clk, _, _, direct := threeKinds(t)
	clk.advance(DefaultRetention)
	if got, want := threads(mustConversations(t, s, ConversationsQuery{})), []string{announceThread}; !slices.Equal(got, want) {
		t.Errorf("threads %q after the retention, want the announcement alone, which lives a week", got)
	}
	_, err := s.ConversationView(t.Context(), direct.Thread)
	wantRefusal(t, err, KindNotFound, "", "has expired")
	_, err = s.ConversationPosts(t.Context(), direct.Thread, 0, 0)
	wantRefusal(t, err, KindNotFound, "", "has expired")
}

func TestConversations_unreadCountsUsersUnreadPosts(t *testing.T) {
	s, _, _ := openIdentityStore(t)
	regAt(t, s, "alpha")
	regAt(t, s, "bravo")
	fromAlpha := mustPost(t, s, posting(sess("alpha"), Target{Agent: userName}))
	mustPost(t, s, posting(sess("alpha"), Target{Agent: userName}))
	fromBravo := mustPost(t, s, posting(sess("bravo"), Target{Agent: userName}))

	p := mustConversations(t, s, ConversationsQuery{})
	if a, b := rowFor(t, p, fromAlpha.Thread).Unread, rowFor(t, p, fromBravo.Thread).Unread; a != 2 || b != 1 {
		t.Errorf("unread alpha %d, bravo %d, want 2 and 1", a, b)
	}
	if _, err := s.ReadThread(t.Context(), Caller{User: true}, fromAlpha.Thread, everyPost); err != nil {
		t.Fatal(err)
	}
	p = mustConversations(t, s, ConversationsQuery{})
	if a, b := rowFor(t, p, fromAlpha.Thread).Unread, rowFor(t, p, fromBravo.Thread).Unread; a != 0 || b != 1 {
		t.Errorf("after reading alpha's thread unread alpha %d, bravo %d, want 0 and 1", a, b)
	}
}

func TestConversations_aRetiredSenderKeepsItsNameAtThePost(t *testing.T) {
	s, _, _ := openIdentityStore(t)
	regAt(t, s, "alpha")
	regAt(t, s, "bravo")
	sent := say(t, s, "alpha", Target{Agent: "bravo"}, "d1")
	if _, _, err := s.Retire(t.Context(), Keyed{}, Caller{Session: sess("alpha")}); err != nil {
		t.Fatal(err)
	}

	if got := threads(mustConversations(t, s, ConversationsQuery{})); !slices.Equal(got, []string{directThread("alpha", "bravo")}) {
		t.Errorf("threads %q, want the retired alpha still named", got)
	}
	if ps := mustPosts(t, s, sent.Thread, 0, 0).Items; len(ps) != 1 || ps[0].From != "alpha" {
		t.Errorf("posts %+v, want alpha's post from alpha", ps)
	}
	c := mustView(t, s, sent.Thread)
	if !slices.Equal(c.Remaining, []string{"bravo"}) || !slices.Equal(c.Thread.Agents, []string{"alpha", "bravo"}) {
		t.Errorf("remaining %q of agents %q, want bravo alone: alpha's row is gone", c.Remaining, c.Thread.Agents)
	}
	regAt(t, s, "alpha")
	if c = mustView(t, s, sent.Thread); !slices.Equal(c.Remaining, []string{"bravo"}) {
		t.Errorf("remaining %q after a new identity took the name alpha, want bravo alone", c.Remaining)
	}
}

// A store read takes its limit as given, 0 for every row, as listing
// does: the HTTP API picks the page size.
func TestConversations_aZeroLimitListsEveryConversation(t *testing.T) {
	s, _, _ := openIdentityStore(t)
	regAt(t, s, "alpha")
	const n = 60
	for i := range n {
		peer := fmt.Sprintf("peer%02d", i)
		regAt(t, s, peer)
		say(t, s, "alpha", Target{Agent: peer}, peer)
	}
	p := mustConversations(t, s, ConversationsQuery{})
	if len(p.Rows) != n || p.Next != 0 || p.NextThread != 0 {
		t.Errorf("%d rows, next %d/%d, want all %d and no cursor", len(p.Rows), p.Next, p.NextThread, n)
	}
	if p = mustConversations(t, s, ConversationsQuery{Limit: n + 1}); len(p.Rows) != n {
		t.Errorf("%d rows under a limit past them, want all %d", len(p.Rows), n)
	}
}

func TestConversation_aZeroLimitPagesEveryPost(t *testing.T) {
	s, _, _ := openIdentityStore(t)
	regAt(t, s, "alpha")
	regAt(t, s, "bravo")
	const n = 120
	var th uint64
	for i := range n {
		th = say(t, s, "alpha", Target{Agent: "bravo"}, fmt.Sprintf("d%03d", i)).Thread
	}
	l := mustPosts(t, s, th, 0, 0)
	if len(l.Items) != n || l.More || l.Total != n {
		t.Errorf("%d posts, more %v, total %d, want all %d, no more and %d", len(l.Items), l.More, l.Total, n, n)
	}
	if l = mustPosts(t, s, th, 0, n+1); len(l.Items) != n || l.More {
		t.Errorf("%d posts, more %v under a limit past them, want all %d and no more", len(l.Items), l.More, n)
	}
}

// pathFixture is a path thread at pathMarotte with a post from its subpath
// pathWeb and one from the name-prefix sibling pathMarotte-old. dave works
// on /workspace and charlie on pathMarotte; alpha on pathWeb, under it.
func pathFixture(t *testing.T) (s *Store, parent, child Posted) {
	t.Helper()
	s, clk, _ := openIdentityStore(t)
	regAt(t, s, "alpha", pathWeb)
	regAt(t, s, "bravo", "/workspace/bravo")
	regAt(t, s, "charlie", pathMarotte)
	regAt(t, s, "dave", "/workspace")
	parent = say(t, s, "bravo", Target{Path: pathMarotte}, "parent")
	clk.advance(time.Minute)
	child = say(t, s, "alpha", Target{Path: pathWeb}, "child")
	clk.advance(time.Minute)
	say(t, s, "dave", Target{Path: pathMarotte + "-old"}, "sibling")
	return s, parent, child
}

func TestConversation_aPathThreadTakesInItsSubpathsWithTheirOrigin(t *testing.T) {
	s, parent, child := pathFixture(t)

	ps := mustPosts(t, s, parent.Thread, 0, 0).Items
	if got, want := postSubjects(ps), []string{"parent", "child"}; !slices.Equal(got, want) {
		t.Fatalf("parent thread posts %q, want %q", got, want)
	}
	if ps[0].Origin != "" || ps[1].Origin != pathWeb {
		t.Errorf("origins %q and %q, want none and %s", ps[0].Origin, ps[1].Origin, pathWeb)
	}
	if c := mustView(t, s, parent.Thread); threadOf(&c.Thread) != pathThread(pathMarotte) || len(c.Remaining) != 0 {
		t.Errorf("thread %+v remaining %q, want the path thread %s and no remaining", c.Thread, c.Remaining, pathMarotte)
	}

	ps = mustPosts(t, s, child.Thread, 0, 0).Items
	if got := postSubjects(ps); !slices.Equal(got, []string{"child"}) || ps[0].Origin != "" {
		t.Errorf("child thread posts %+v, want child alone with no origin", ps)
	}
}

func TestConversation_aPathThreadsFollowersReachItsPosts(t *testing.T) {
	s, parent, _ := pathFixture(t)
	// bravo follows by posting; charlie and dave work at or above the path;
	// alpha works under it, which a post at the path does not reach.
	want := []string{"bravo", "charlie", "dave"}
	if got := mustView(t, s, parent.Thread).Followers; !slices.Equal(got, want) {
		t.Errorf("followers %q, want %q", got, want)
	}
}

func TestReservations_aPathThreadsReservationsCarryTheirPlace(t *testing.T) {
	s, _, _ := pathFixture(t)
	mustReserve(t, s, reserving("alpha", pathWeb, time.Hour))
	mustReserve(t, s, reserving("charlie", "/workspace/other", time.Hour))
	if q := mustQueue(t, s, reserving("bravo", pathMarotte, time.Hour)); q.Reservation.Place != 1 {
		t.Errorf("bravo's queue answer place %d, want 1", q.Reservation.Place)
	}
	if q := mustQueue(t, s, reserving("dave", pathMarotte, time.Hour)); q.Reservation.Place != 2 {
		t.Errorf("dave's queue answer place %d, want 2", q.Reservation.Place)
	}

	got, err := reservationItems(s.Reservations(t.Context(), owner, ReservationQuery{Path: pathMarotte}))
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		holder, path, state, relation string
		place                         int
	}
	want := []row{
		{"alpha", pathWeb, reservationHeld, relationUnknown, 0},
		{"bravo", pathMarotte, reservationQueued, relationUnknown, 1},
		{"dave", pathMarotte, reservationQueued, relationUnknown, 2},
	}
	var rows []row
	for _, e := range got {
		rows = append(rows, row{e.Holder, e.Path, e.State, e.Relation, e.Place})
	}
	if !slices.Equal(rows, want) {
		t.Errorf("reservations %+v, want %+v", rows, want)
	}
}

func TestReservations_holderKeepsTheNamedIdentitysEntries(t *testing.T) {
	s, _ := agentFixture(t)
	mustReserve(t, s, reserving("bravo", "/workspace/bravo", time.Hour))
	list := func(holder string) []Reservation {
		t.Helper()
		rs, err := reservationItems(s.Reservations(t.Context(), owner, ReservationQuery{Holder: holder}))
		if err != nil {
			t.Fatal(err)
		}
		return rs
	}
	type row struct {
		path, state string
		place       int
	}
	var rows []row
	for _, e := range list("alpha") {
		rows = append(rows, row{e.Path, e.State, e.Place})
	}
	// Id order: alpha queued on pathAPI before it took pathWeb.
	if want := []row{{pathAPI, reservationQueued, 1}, {pathWeb, reservationHeld, 0}}; !slices.Equal(rows, want) {
		t.Errorf("alpha's reservations %+v, want %+v", rows, want)
	}
	for _, name := range []string{"nobody", userName} {
		if got := list(name); len(got) != 0 {
			t.Errorf("holder %s: %+v, want none", name, got)
		}
	}
}

func TestConversation_postsCountTheirReaders(t *testing.T) {
	s, parent, _ := pathFixture(t)
	mustAck(t, s, sess("charlie"), 1<<62)

	p := mustPosts(t, s, parent.Thread, 0, 0).Items[0]
	// charlie and dave work at or above the path; charlie has read it.
	if p.Recipients != 2 || p.Read != 1 {
		t.Errorf("read %d of %d, want 1 of 2", p.Read, p.Recipients)
	}
}

func TestConversation_aPostTheUserReadInTheUIReadsRead(t *testing.T) {
	s, _, _ := openIdentityStore(t)
	regAt(t, s, "alpha")
	regAt(t, s, "bravo")
	mustPost(t, s, posting(sess("alpha"), Target{Agent: userName}))
	mustPost(t, s, posting(sess("bravo"), Target{Agent: userName}))
	second := mustPost(t, s, posting(sess("alpha"), Target{Agent: userName}))
	if _, err := s.ReadThread(t.Context(), Caller{User: true}, second.Thread, everyPost); err != nil {
		t.Fatal(err)
	}

	// bravo's unread post holds @user's read cursor below alpha's second.
	if p := mustPosts(t, s, second.Thread, 0, 0).Items[1]; p.Read != 1 || p.Recipients != 1 {
		t.Errorf("alpha's second post read %d of %d, want 1 of 1", p.Read, p.Recipients)
	}
	rc, err := s.MessageReceipts(t.Context(), second.Message)
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.Recipients) != 1 || rc.Recipients[0].State != receiptRead {
		t.Errorf("receipts %+v, want @user read", rc.Recipients)
	}
}

func TestConversation_marksOnlyThePostsTheUserHasNotRead(t *testing.T) {
	s, _, _ := openIdentityStore(t)
	regAt(t, s, "alpha")
	toUser := mustPost(t, s, posting(sess("alpha"), Target{Agent: userName}))
	mustPost(t, s, userPosting(Target{Agent: "alpha"}))

	unread := func() []bool {
		var out []bool
		for _, p := range mustPosts(t, s, toUser.Thread, 0, 0).Items {
			out = append(out, p.Unread)
		}
		return out
	}
	// alpha's post reached @user unread; @user's own post went to alpha.
	if got, want := unread(), []bool{true, false}; !slices.Equal(got, want) {
		t.Errorf("unread %v, want %v", got, want)
	}
	if _, err := s.ReadThread(t.Context(), Caller{User: true}, toUser.Thread, everyPost); err != nil {
		t.Fatal(err)
	}
	if got, want := unread(), []bool{false, false}; !slices.Equal(got, want) {
		t.Errorf("unread after ReadThread %v, want %v", got, want)
	}
}

func TestConversation_pagesOlderPostsOldestFirst(t *testing.T) {
	s, clk, _ := openIdentityStore(t)
	regAt(t, s, "alpha")
	regAt(t, s, "bravo")
	var th uint64
	for _, subject := range []string{"d1", "d2", "d3"} {
		th = say(t, s, "alpha", Target{Agent: "bravo"}, subject).Thread
		clk.advance(time.Minute)
	}

	newest := mustPosts(t, s, th, 0, 2)
	if got, want := postSubjects(newest.Items), []string{"d2", "d3"}; !slices.Equal(got, want) {
		t.Fatalf("newest page %q, want %q", got, want)
	}
	if !newest.More || newest.Total != 3 {
		t.Errorf("newest page more %v total %d, want more and 3", newest.More, newest.Total)
	}
	older := mustPosts(t, s, th, newest.Items[0].ID, 2)
	if got := postSubjects(older.Items); !slices.Equal(got, []string{"d1"}) || older.More || older.Total != 3 {
		t.Errorf("older page %q more %v total %d, want d1, no more and 3", got, older.More, older.Total)
	}
}

func TestConversation_aDirectThreadsRemainingNamesItsAgentsAndMarksUsersPosts(t *testing.T) {
	s, _, _ := openIdentityStore(t)
	regAt(t, s, "alpha")
	sent := mustPost(t, s, userPosting(Target{Agent: "alpha"}))
	mustPost(t, s, posting(sess("alpha"), Target{Agent: userName}))

	c := mustView(t, s, sent.Thread)
	if got, want := threadOf(&c.Thread), directThread("alpha", userName); got != want {
		t.Errorf("thread %q, want %q", got, want)
	}
	// @user has no agent card, so remaining never names it.
	if !slices.Equal(c.Remaining, []string{"alpha"}) || len(c.Followers) != 0 {
		t.Errorf("remaining %q, followers %q, want alpha alone and no followers", c.Remaining, c.Followers)
	}
	if ps := mustPosts(t, s, sent.Thread, 0, 0).Items; len(ps) != 2 || !ps[0].FromUser || ps[1].FromUser {
		t.Errorf("posts %+v, want @user's first and marked, alpha's unmarked", ps)
	}
}

func TestConversation_theCardsThreadAndUnknownIDsAreNotFound(t *testing.T) {
	s := openTestStore(t)
	var cards uint64
	if err := s.db.View(t.Context(), func(r *bolttable.ReadTx) error {
		var err error
		cards, _, _, err = s.t.threadKey.Lookup(r, []byte(cardsKey))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uint64{cards, 9999} {
		_, err := s.ConversationView(t.Context(), id)
		wantRefusal(t, err, KindNotFound, "", "no conversation")
		_, err = s.ConversationPosts(t.Context(), id, 0, 0)
		wantRefusal(t, err, KindNotFound, "", "no conversation")
		_, err = s.ReadThread(t.Context(), Caller{User: true}, id, everyPost)
		wantRefusal(t, err, KindNotFound, "", "no conversation")
	}
}

func TestMessageReceipts_listsADelegateButNotItsParentsCopy(t *testing.T) {
	s, _, _ := openIdentityStore(t)
	regAt(t, s, "alpha")
	regAt(t, s, "bravo")
	review := scopedDelegate(t, s, "alpha", "review", func(g *Grant) { g.AllowAgents = []string{"bravo"} })
	sent := say(t, s, "bravo", Target{Agent: review.Name}, "for review")

	rc, err := s.MessageReceipts(t.Context(), sent.Message)
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.Recipients) != 1 || rc.Recipients[0].Name != review.Name || rc.Recipients[0].State != receiptUnread {
		t.Errorf("recipients %+v, want %s unread alone", rc.Recipients, review.Name)
	}
	if p := mustPosts(t, s, sent.Thread, 0, 0).Items[0]; p.Recipients != 1 {
		t.Errorf("post counts %d recipients, want the delegate alone", p.Recipients)
	}
	if n := rowFor(t, mustConversations(t, s, ConversationsQuery{}), sent.Thread).Participants; n != 2 {
		t.Errorf("%d participants, want bravo and the delegate: alpha holds only a copy", n)
	}
	_, err = s.MessageReceipts(t.Context(), 9999)
	wantRefusal(t, err, KindNotFound, "", "no message")
}

func TestReadThread_aPathConversationTakesInItsSubpaths(t *testing.T) {
	s, _, _ := openIdentityStore(t)
	regAt(t, s, "alpha", pathWeb)
	parent := mustPost(t, s, userPosting(Target{Path: pathMarotte}))
	child := say(t, s, "alpha", Target{Path: pathWeb}, "child")

	p := mustConversations(t, s, ConversationsQuery{})
	if a, b := rowFor(t, p, parent.Thread).Unread, rowFor(t, p, child.Thread).Unread; a != 1 || b != 1 {
		t.Errorf("unread parent %d, child %d, want the child's post in both", a, b)
	}
	n, err := s.ReadThread(t.Context(), Caller{User: true}, parent.Thread, everyPost)
	if err != nil || n != 1 {
		t.Fatalf("ReadThread stamped %d (%v), want the child's post", n, err)
	}
	p = mustConversations(t, s, ConversationsQuery{})
	if a, b := rowFor(t, p, parent.Thread).Unread, rowFor(t, p, child.Thread).Unread; a != 0 || b != 0 {
		t.Errorf("after reading the parent unread parent %d, child %d, want 0 and 0", a, b)
	}
}
