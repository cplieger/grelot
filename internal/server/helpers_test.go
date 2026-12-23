package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// The test guard's principal header is "session <id> [stale]" or
// "key <id> [revoked|all|other]": a session holds the agent scope through
// the person's role and is recent unless stale; a key holds the agent scope,
// every scope with all, or only scopeOther with other (scopeOther standing
// in for a scope another library registers), and a revoked key is refused.
const scopeOther = "other"

// testPrincipal is a parsed principal header.
type testPrincipal struct {
	Principal
	mark string
}

func parsePrincipal(r *http.Request) (testPrincipal, bool) {
	f := strings.Fields(r.Header.Get("Principal"))
	if len(f) < 2 || len(f) > 3 || (f[0] != "session" && f[0] != "key") {
		return testPrincipal{}, false
	}
	var p testPrincipal
	p.ID, p.Key = f[1], f[0] == "key"
	if len(f) == 3 {
		p.mark = f[2]
	}
	return p, true
}

func (p testPrincipal) scopes() []string {
	switch p.mark {
	case "all":
		return []string{scopeAgent, scopeOther}
	case "other":
		return []string{scopeOther}
	}
	return []string{scopeAgent}
}

// testHint is session id's account hint: 128 bits of base64url.
func testHint(id string) string {
	sum := sha256.Sum256([]byte(id))
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}

// testGuard admits a row by its Access for the principal header's
// credential.
type testGuard struct{}

func refusalOf(a httpwire.Access, p testPrincipal, ok bool) errcode.Code {
	switch {
	case !ok:
		return "auth_required"
	case p.Key && p.mark == "revoked":
		return "auth_key_invalid"
	case p.Key && a.PersonOnly:
		return "person_required"
	case p.Key && a.Class == httpwire.Session:
		return "auth_session_required"
	case p.Key && a.Scope != "" && !slices.Contains(p.scopes(), a.Scope):
		return "auth_scope_required"
	case !p.Key && a.Class == httpwire.Key:
		return "auth_key_required"
	case !p.Key && a.RecentAuth && p.mark == "stale":
		return "auth_recent_auth_required"
	}
	return ""
}

func (testGuard) Admit(r *http.Request, a httpwire.Access, _ bool) Decision {
	p, ok := parsePrincipal(r)
	switch code := refusalOf(a, p, ok); code {
	case "":
	case "auth_required", "auth_key_invalid":
		return Decision{Refusal: &httpwire.Error{Code: code, Message: "refused"}, Challenge: `Bearer realm="grelot"`}
	case "auth_scope_required":
		return Decision{Refusal: &httpwire.Error{Code: code, Message: "refused"}, Challenge: `Bearer realm="grelot", error="insufficient_scope"`}
	default:
		return Decision{Refusal: &httpwire.Error{Code: code, Message: "refused"}}
	}
	if p.Key {
		return Decision{Who: p.Principal, Scheme: schemeKey}
	}
	return Decision{Who: p.Principal, Scheme: schemeSession, Hint: testHint(p.ID)}
}

func (testGuard) Codes(a httpwire.Access) []errcode.Code { return AdmitterCodes(a) }

// matrixGuard is testGuard as httpwire's guard for AccessMatrix, which
// needs a ShapeGuard: each principal it admits carries its parsed header.
type matrixGuard struct{ testGuard }

func (g matrixGuard) Admit(r *http.Request, _ string, a httpwire.Access, holds bool) httpwire.Admission {
	if a.Class == httpwire.Public {
		return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
	}
	d := g.testGuard.Admit(r, a, holds)
	if d.Refusal != nil {
		return httpwire.Refuse(httpwire.Principal{}, d.Refusal, d.Challenge)
	}
	p, _ := parsePrincipal(r)
	if p.Key {
		return httpwire.Admitted(r.Context(), httpwire.KeyPrincipal(p.Credential(), p), d.Scheme)
	}
	return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal(p.Credential(), d.Hint, p), d.Scheme)
}

// matrixExpect is testGuard's policy as AccessMatrix's Expect: the
// credential c stands for the principal its Apply header carries.
func matrixExpect(a httpwire.Access, c httpwiretest.Credential) errcode.Code {
	if a.Class == httpwire.Public {
		return ""
	}
	var p testPrincipal
	ok := true
	switch c.Kind {
	case httpwiretest.None:
		ok = false
	case httpwiretest.KeyInvalid:
		p.Key, p.mark = true, "revoked"
	case httpwiretest.Key:
		p.Key = true
		if slices.Contains(c.Scopes, scopeOther) {
			p.mark = "all"
		}
	case httpwiretest.Session:
		p.mark = "stale"
	case httpwiretest.SessionRecent:
	}
	return refusalOf(a, p, ok)
}

func (matrixGuard) Shape(pr httpwire.Principal) httpwire.Shape {
	p, ok := pr.Ext().(testPrincipal)
	switch {
	case !ok:
		return httpwire.Shape{Principal: httpwire.ShapeAnonymous}
	case p.Key:
		return httpwire.Shape{Principal: httpwire.ShapeKey, Scopes: p.scopes()}
	}
	return httpwire.Shape{Principal: httpwire.ShapeSession, Scopes: p.scopes()}
}

func (matrixGuard) Shapes() []httpwire.Shape {
	return []httpwire.Shape{
		{Principal: httpwire.ShapeAnonymous},
		{Principal: httpwire.ShapeSession, Scopes: []string{scopeAgent}},
		{Principal: httpwire.ShapeKey, Scopes: []string{scopeAgent}},
		{Principal: httpwire.ShapeKey, Scopes: []string{scopeAgent, scopeOther}},
	}
}

func (matrixGuard) Admits(s httpwire.Shape, a httpwire.Access) bool {
	switch {
	case a.Class == httpwire.Public:
		return true
	case s.Principal == httpwire.ShapeAnonymous, a.RecentAuth:
		return false
	case s.Principal == httpwire.ShapeKey:
		return a.Class != httpwire.Session && !a.PersonOnly && (a.Scope == "" || slices.Contains(s.Scopes, a.Scope))
	}
	return a.Class != httpwire.Key
}

// binding is the (key id, agent session) pair an identity is bound to.
type binding struct{ key, session string }

// fakeIdentities names identities in memory: a key acts as the identity
// bound to it and its acting.Session; a person session always as @user,
// id 1. old holds old names in their window, retired the ids of retired
// identities.
type fakeIdentities struct {
	names   map[ids.Identity]ids.Name
	old     map[ids.Name]ids.Identity
	retired map[ids.Identity]bool
	acts    map[binding]ids.Identity
	// dormant holds a dormant identity's lease end.
	dormant map[ids.Identity]time.Time
	// namesErr fails every Names read, as a store whose request ended
	// after its write committed does; the writes' own resolution still runs.
	namesErr error
	// asked holds the session of each Act question a key's call asked.
	asked []string
}

func newIdentities() *fakeIdentities {
	return &fakeIdentities{
		names:   map[ids.Identity]ids.Name{1: "user", 2: "ada", 3: "bob", 4: "zed"},
		old:     map[ids.Name]ids.Identity{"amy": 2},
		retired: map[ids.Identity]bool{4: true},
		acts:    map[binding]ids.Identity{{"k1", "test:s-ada"}: 2, {"k2", "test:s-bob"}: 3},
	}
}

// rename gives id the name to, keeping its old name in the window.
func (f *fakeIdentities) rename(id ids.Identity, to ids.Name) {
	f.old[f.names[id]] = id
	f.names[id] = to
}

// resolve answers the live identity holding n, or with current false the
// one n names in its old-name window, old set; the stores call it inside
// their writes and reads.
func (f *fakeIdentities) resolve(n ids.Name, current bool) (id ids.Identity, old, ok bool) {
	for id, m := range f.names {
		if m == n && !f.retired[id] {
			return id, false, true
		}
	}
	if id, ok := f.old[n]; ok && !current {
		return id, true, true
	}
	return 0, false, false
}

// resolveAll answers ns resolved as a post's lists resolve them, filling
// p's unmatched and renamed names.
func (f *fakeIdentities) resolveAll(ns []ids.Name, p *store.Posted) []ids.Identity {
	var who []ids.Identity
	for _, n := range ns {
		id, old, ok := f.resolve(n, false)
		switch {
		case !ok:
			p.Unmatched = append(p.Unmatched, n)
		case old:
			p.Renamed = append(p.Renamed, store.Renamed{Name: n, Now: id})
			fallthrough
		default:
			who = append(who, id)
		}
	}
	return who
}

func (f *fakeIdentities) Names(_ context.Context, who []ids.Identity) (map[ids.Identity]store.Named, error) {
	if f.namesErr != nil {
		return nil, f.namesErr
	}
	return f.named(who...), nil
}

// named answers who's names as a store resolves them inside its transaction.
func (f *fakeIdentities) named(who ...ids.Identity) map[ids.Identity]store.Named {
	out := map[ids.Identity]store.Named{}
	for _, id := range who {
		if n, ok := f.names[id]; ok {
			out[id] = store.Named{Name: n, Registered: !f.retired[id], DormantSince: f.dormant[id]}
		}
	}
	return out
}

func (f *fakeIdentities) Act(_ context.Context, a store.ActQuery) (store.Bound, error) {
	if !a.Key {
		return store.Bound{ID: 1}, nil
	}
	f.asked = append(f.asked, a.Session)
	id, ok := f.acts[binding{a.KeyID, a.Session}]
	if !ok {
		return store.Bound{}, store.ErrNotFound
	}
	if a.As == "" {
		return store.Bound{ID: id}, nil
	}
	for d, n := range f.names {
		if string(n) == a.As && strings.HasPrefix(a.As, string(f.names[id])+"/") && !f.retired[d] {
			return store.Bound{ID: d}, nil
		}
	}
	return store.Bound{}, store.ErrNotFound
}

// routedPost is a post as the fake store routed it: the ids its names
// resolved to in the write, and its direct target's id.
type routedPost struct {
	store.PostWrite
	Routed  []ids.Identity
	Readers []ids.Identity
}

// fakeMessages records posts, follows, removals and acks. hint is the
// follow hint the next post answers; beforeWrite runs inside a post's
// write before its names resolve; removed holds the tombstones of msgs
// and announcements; root is the root an about read answers; followErr
// is what every follow and unfollow answers when set; now is the server's
// clock. Every identity reads one
// delivery log: messages 1 to 3 are read, and read and lastRead hold
// what the acks marked.
type fakeMessages struct {
	now         time.Time
	mu          sync.Mutex
	ids         *fakeIdentities
	beforeWrite func()
	onInbox     func()
	hint        *store.Target
	root        *store.HistoryRoot
	comments    []store.Message
	polls       []store.PollLink
	postErr     error
	inboxErr    error
	replaceErr  error
	replaces    []store.Replace
	rearmed     int
	unchanged   bool
	followErr   error
	queries     []store.HistoryQuery
	posts       []routedPost
	follows     []store.Follow
	removed     map[ids.MessageRef]*store.Removal
	removes     []store.Remove
	deleted     []ids.Thread
	notices     []store.Notice
	// extra are messages past the five msgs answers, and threads the
	// conversations in place of the one default, for paging tests.
	extra    []store.Message
	threads  []store.Conversation
	acks     []store.Ack
	read     map[uint64]bool
	lastRead map[ids.Identity]time.Time
}

// Post resolves p's names after beforeWrite, as the store does inside its
// write transaction; a post by an agent (not @user, 1) gets a retract
// deadline an hour after it.
func (f *fakeMessages) Post(_ context.Context, p *store.PostWrite) (store.Posted, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.beforeWrite != nil {
		f.beforeWrite()
	}
	if f.postErr != nil {
		return store.Posted{}, f.postErr
	}
	out := store.Posted{FollowHint: f.hint}
	var who []ids.Identity
	r := routedPost{PostWrite: *p}
	if p.Target.Kind == rule.ThreadDirect {
		id, old, ok := f.ids.resolve(p.To, false)
		if !ok {
			return store.Posted{}, &store.UnknownNameError{Name: p.To}
		}
		if old {
			out.Renamed = append(out.Renamed, store.Renamed{Name: p.To, Now: id})
		}
		r.Target.Direct = id
	}
	r.Routed = f.ids.resolveAll(p.Names, &out)
	r.Readers = f.ids.resolveAll(p.NotifyRead, &out)
	f.posts = append(f.posts, r)
	at := time.Unix(0, 0).UTC()
	log := f.log()
	out.Message = store.Message{ID: log[len(log)-1].ID + 1, Thread: 7, Sender: p.Sender, Target: r.Target, Subject: p.Subject, Body: p.Body, Choice: p.Choice, About: p.About, Wake: p.Wake, At: at, SecretWarned: p.SecretWarned}
	if p.About.Kind != rule.AboutNone {
		out.Message.About.Subject = "s"
		out.Comments = 1
	}
	if pw := p.Poll; pw != nil {
		pl := &store.Poll{ClosesAt: at.Add(pw.ClosesIn), BallotCount: pw.BallotCount, Task: pw.Task}
		for _, o := range pw.Options {
			pl.Options = append(pl.Options, rule.OptionCount{Option: o})
		}
		out.Message.Poll = pl
	}
	if p.Sender != 1 {
		out.RetractBy = at.Add(store.RetractWindow)
	}
	f.extra = append(f.extra, out.Message)
	for _, r := range out.Renamed {
		who = append(who, r.Now)
	}
	out.Names = f.ids.named(who...)
	return out, nil
}

// Remove tombstones a message of the log or announcements: posts and
// announcements 1 to 5 were posted by ada (2) at second 0 to 4, and a
// retract is open until RetractWindow after.
func (f *fakeMessages) Remove(_ context.Context, r store.Remove) (store.Removed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removes = append(f.removes, r)
	ms := f.log()
	if r.Ref.Kind == ids.MessageAnnouncement {
		ms = f.applied(announcements())
	}
	i := slices.IndexFunc(ms, func(m store.Message) bool { return m.Ref() == r.Ref })
	if i < 0 {
		return store.Removed{}, store.ErrNotFound
	}
	m := ms[i]
	retract := r.Kind == store.RemovalRetracted
	switch {
	case retract && r.By != m.Sender:
		return store.Removed{}, store.ErrNotSender
	case m.Removal != nil:
		return store.Removed{Message: m, Names: f.ids.named(m.Identities()...)}, nil
	case retract && !f.now.Before(m.At.Add(store.RetractWindow)):
		return store.Removed{}, store.ErrRetractClosed
	}
	if f.removed == nil {
		f.removed = map[ids.MessageRef]*store.Removal{}
	}
	f.removed[r.Ref] = &store.Removal{Kind: r.Kind, By: r.By, At: f.now}
	m.Removal, m.Subject, m.Body = f.removed[r.Ref], "", ""
	return store.Removed{Message: m, Names: f.ids.named(m.Identities()...), First: true}, nil
}

// DeleteThread answers a deleted thread store.ErrNotFound.
func (f *fakeMessages) DeleteThread(_ context.Context, d store.ThreadDelete) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if slices.Contains(f.deleted, d.ID) {
		return store.ErrNotFound
	}
	f.deleted = append(f.deleted, d.ID)
	return nil
}

// log is msgs, then extra and the posts in commit order, each its place
// in that order as its seq, with the tombstones applied.
func (f *fakeMessages) log() []store.Message {
	ms := append(msgs(), f.extra...)
	for i := range ms {
		ms[i].Seq = uint64(i + 1)
	}
	return f.applied(ms)
}

// applied is ms with the tombstones applied.
func (f *fakeMessages) applied(ms []store.Message) []store.Message {
	for i := range ms {
		if r := f.removed[ms[i].Ref()]; r != nil {
			ms[i].Removal, ms[i].Subject, ms[i].Body = r, "", ""
		}
	}
	return ms
}

// announcements is msgs as announcements, ids 1 to 5.
func announcements() []store.Message {
	out := msgs()
	for i := range out {
		out[i].Target = store.Target{Kind: rule.ThreadAnnounce}
	}
	return out
}

// Replace answers replaceErr when set, else the message with r's text as
// its sender reads it, rearmed re-armed and Changed unless unchanged.
func (f *fakeMessages) Replace(_ context.Context, r *store.Replace) (store.Replaced, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replaces = append(f.replaces, *r)
	if f.replaceErr != nil {
		return store.Replaced{}, f.replaceErr
	}
	ms := f.log()
	if r.Ref.Kind == ids.MessageAnnouncement {
		ms = f.applied(announcements())
	}
	i := slices.IndexFunc(ms, func(m store.Message) bool { return m.Ref() == r.Ref })
	if i < 0 {
		return store.Replaced{}, store.ErrNotFound
	}
	m := ms[i]
	m.Subject, m.Body, m.SecretWarned, m.ReplacedAt = r.Subject, r.Body, r.SecretWarned, f.now
	if r.Choice != nil {
		m.Choice = *r.Choice
	}
	return store.Replaced{Message: m, Names: f.ids.named(m.Identities()...), Rearmed: f.rearmed, Changed: !f.unchanged, RetractBy: m.At.Add(store.RetractWindow)}, nil
}

// fakeNow is newHarness's clock.
var fakeNow = time.Unix(1000, 0).UTC()

// fakeHead is the fake inbox's commit stamp head, apart from every clock
// reading the tests make, so a token that took the clock in its place
// fails.
var fakeHead = time.Unix(700, 0).UTC()

// msgs is the fixed message log the reads page over, ids 1 to 5.
func msgs() []store.Message {
	out := make([]store.Message, 5)
	for i := range out {
		out[i] = store.Message{ID: ids.Message(i + 1), Thread: 7, Sender: 2, Subject: "s", Body: "b", Wake: "none", About: store.About{Kind: rule.AboutNone}, Target: store.Target{Kind: "path", Path: "/workspace/x"}, At: time.Unix(int64(i), 0).UTC()}
	}
	return out
}

// History pages over the log, and on an about read over comments, the
// ballots of q's choice alone when it names one, answering root; it
// records each query.
func (f *fakeMessages) History(_ context.Context, q *store.HistoryQuery) (store.HistoryPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, *q)
	rows := f.log()
	if q.About.Kind != "" {
		cs := slices.DeleteFunc(slices.Clone(f.comments), func(m store.Message) bool { return q.Choice != "" && m.Choice != q.Choice })
		return store.HistoryPage{Root: f.root, Page: pageOf(cs, q.Window, func(m store.Message) uint64 { return uint64(m.ID) })}, nil
	}
	return store.HistoryPage{Page: pageOf(rows, q.Window, func(m store.Message) uint64 { return uint64(m.ID) })}, nil
}

func (f *fakeMessages) Conversations(_ context.Context, _ ids.Identity, w store.Window) (store.Page[store.Conversation], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cs := []store.Conversation{{Thread: 7, Last: msgs()[4], Target: msgs()[4].Target, Unread: 2}}
	if f.threads != nil {
		cs = slices.Clone(f.threads)
	}
	for i := range cs {
		cs[i].Last = f.applied([]store.Message{cs[i].Last})[0]
	}
	return pageOf(cs, w, func(c store.Conversation) uint64 { return uint64(c.Thread) }), nil
}

func (f *fakeMessages) Inbox(_ context.Context, _ ids.Identity, w store.Window) (store.InboxPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.onInbox != nil {
		f.onInbox()
	}
	if f.inboxErr != nil {
		return store.InboxPage{}, f.inboxErr
	}
	unread := slices.DeleteFunc(f.log()[3:], func(m store.Message) bool { return f.read[m.Seq] })
	in := store.InboxPage{Head: fakeHead, Page: pageOf(unread, w, func(m store.Message) uint64 { return m.Seq }), Notices: slices.Clone(f.notices)}
	var who []ids.Identity
	for i := range in.Page.Rows {
		m := &in.Page.Rows[i]
		who = append(who, m.Sender, m.Target.Direct)
		if m.Removal != nil {
			who = append(who, m.Removal.By)
		}
	}
	for i := range in.Notices {
		who = append(who, in.Notices[i].By)
	}
	in.Names = f.ids.named(who...)
	return in, nil
}

func (f *fakeMessages) Ack(_ context.Context, who ids.Identity, a store.Ack) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acks = append(f.acks, a)
	if f.read == nil {
		f.read = map[uint64]bool{}
	}
	if f.lastRead == nil {
		f.lastRead = map[ids.Identity]time.Time{}
	}
	for seq := a.Lo; a.Hi != 0 && seq <= a.Hi; seq++ {
		f.read[seq] = true
	}
	f.notices = slices.DeleteFunc(f.notices, func(n store.Notice) bool { return n.ID <= a.NoticeThrough })
	f.lastRead[who] = a.At
	return nil
}

// Unread counts the inbox's unread messages: a message posted with a wake
// wakes, one posted with none is quiet.
func (f *fakeMessages) Unread(context.Context, ids.Identity) (store.Unread, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var u store.Unread
	for _, m := range f.log()[3:] {
		switch {
		case f.read[m.Seq]:
		case m.Wake == rule.WakeNone:
			u.Quiet++
		default:
			u.Wake++
		}
	}
	return u, nil
}

// lastReadOf answers who's newest ack's time, zero before its first.
func (f *fakeMessages) lastReadOf(who ids.Identity) time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastRead[who]
}

// Receipts answers posts 1 to 5 as read by bob and unread by ada, and
// announcements 1 to 5 as read by ada alone, so post:N and announcement:N
// answer apart.
func (*fakeMessages) Receipts(_ context.Context, ref ids.MessageRef, _ ids.Identity) ([]store.Receipt, error) {
	switch {
	case ref.ID > 5:
		return nil, store.ErrNotFound
	case ref.Kind == ids.MessageAnnouncement:
		return []store.Receipt{{Who: 2, Read: time.Unix(8, 0).UTC()}}, nil
	}
	return []store.Receipt{{Who: 3, Woken: true, Read: time.Unix(9, 0).UTC()}, {Who: 2}}, nil
}

func (f *fakeMessages) Follow(_ context.Context, fl store.Follow) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.followErr != nil {
		return f.followErr
	}
	f.follows = append(f.follows, fl)
	return nil
}

func (f *fakeMessages) Unfollow(_ context.Context, fl store.Follow) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.followErr != nil {
		return f.followErr
	}
	f.follows = slices.DeleteFunc(f.follows, func(g store.Follow) bool { return g.Target == fl.Target && g.Who == fl.Who })
	return nil
}

// TaskPolls answers the configured links, whatever the task.
func (f *fakeMessages) TaskPolls(context.Context, ids.Task) ([]store.PollLink, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.polls), nil
}

// fakeReservations keeps reservations in memory.
type fakeReservations struct {
	ids      *fakeIdentities
	parents  map[ids.Identity]ids.Identity
	rows     []store.Reservation
	released []store.Released
	mu       sync.Mutex
}

// freedAt is when the fake's releases free a path.
var freedAt = time.Unix(4000, 0).UTC()

// overlap reports whether one of two paths is the other or under it.
func overlap(a, b ids.WorkPath) bool {
	return a == b || strings.HasPrefix(string(a), string(b)+"/") || strings.HasPrefix(string(b), string(a)+"/")
}

// reserved answers r with its names, as a write reads them in its
// transaction.
func (f *fakeReservations) reserved(r store.Reservation) store.Reserved {
	return store.Reserved{Reservation: r, Names: f.ids.named(r.Holder)}
}

func (f *fakeReservations) Reserve(_ context.Context, r *store.Reservation) (store.Reserved, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	got := *r
	got.ID = ids.Reservation(len(f.rows) + len(f.released) + 1)
	f.rows = append(f.rows, got)
	f.released = slices.DeleteFunc(f.released, func(x store.Released) bool { return overlap(x.Path, got.Path) })
	return f.reserved(got), nil
}

func (f *fakeReservations) find(id ids.Reservation, by ids.Identity) (int, error) {
	for i := range f.rows {
		if f.rows[i].ID == id && f.rows[i].Holder == by {
			return i, nil
		}
	}
	return 0, store.ErrNotFound
}

func (f *fakeReservations) Renew(_ context.Context, id ids.Reservation, by ids.Identity, until time.Time) (store.Reserved, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i, err := f.find(id, by)
	if err != nil {
		return store.Reserved{}, err
	}
	f.rows[i].Expires = until
	return f.reserved(f.rows[i]), nil
}

func (f *fakeReservations) Release(_ context.Context, id ids.Reservation, by ids.Identity) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	i, err := f.find(id, by)
	if err != nil {
		return err
	}
	r := f.rows[i]
	f.released = append(f.released, store.Released{ID: r.ID, Path: r.Path, Task: r.Task, LastHolder: r.Holder, FreedSince: freedAt, Reason: store.FreedReleased})
	f.rows = slices.Delete(f.rows, i, i+1)
	return nil
}

func (f *fakeReservations) OnPath(_ context.Context, path ids.WorkPath, w store.Window) (store.PathReservations, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var held []store.Reservation
	for _, r := range f.rows {
		if overlap(r.Path, path) {
			held = append(held, r)
		}
	}
	out := store.PathReservations{Held: pageOf(held, w, func(r store.Reservation) uint64 { return uint64(r.ID) })}
	for _, r := range f.released {
		if overlap(r.Path, path) {
			out.Released = append(out.Released, r)
		}
	}
	return out, nil
}

func (f *fakeReservations) Reservations(_ context.Context, holder ids.Identity, w store.Window) (store.Page[store.Reservation], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var mine []store.Reservation
	for _, r := range f.rows {
		if r.Holder == holder {
			mine = append(mine, r)
		}
	}
	return pageOf(mine, w, func(r store.Reservation) uint64 { return uint64(r.ID) }), nil
}

func (f *fakeReservations) Holders(_ context.Context, paths []ids.WorkPath, by ids.Identity) ([]store.Reservation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.Reservation
	for _, r := range f.rows {
		if r.Holder == by || r.Holder == f.parents[by] {
			continue
		}
		for _, p := range paths {
			if p == r.Path || strings.HasPrefix(string(p), string(r.Path)+"/") {
				out = append(out, r)
				break
			}
		}
	}
	return out, nil
}

// pageOf answers the page of rows, ascending by key, that w selects; a
// position is the key as decimal text.
func pageOf[T any](rows []T, w store.Window, key func(T) uint64) store.Page[T] {
	lo, hi := 0, len(rows)
	if w.After != nil {
		var at uint64
		_ = json.Unmarshal(w.After, &at)
		i := slices.IndexFunc(rows, func(r T) bool { return key(r) == at })
		if w.Back {
			hi = i
		} else {
			lo = i + 1
		}
	}
	if w.Back {
		lo = max(lo, hi-w.Limit)
	} else {
		hi = min(hi, lo+w.Limit)
	}
	p := store.Page[T]{Rows: rows[lo:hi], Offset: int64(lo), Total: int64(len(rows))}
	pos := func(r T) []byte { b, _ := json.Marshal(key(r)); return b }
	if hi < len(rows) && hi > lo {
		p.Next = pos(rows[hi-1])
	}
	if lo > 0 && hi > lo {
		p.Prev = pos(rows[lo])
	}
	return p
}

// harness is an API over the fakes.
type harness struct {
	api *httpwire.API
	// handler is api as the composition serves it.
	handler http.Handler
	ids     *fakeIdentities
	msg     *fakeMessages
	res     *fakeReservations
	agt     *fakeAgents
	wakes   *fakeWakes
	hooks   *fakeHooks
}

func testOptions(t testing.TB) []httpwire.Option {
	t.Helper()
	l, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{})
	if err != nil {
		t.Fatal(err)
	}
	return []httpwire.Option{
		httpwire.WithKeyRate(l),
		httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return nil, nil }),
		httpwire.WithClientFloor(httpwire.ClientFloor{
			Below:   func(v string) bool { return v == "1.0.0" },
			Message: func(string) string { return "install grelot 2" },
		}),
	}
}

// testOrigins is the origin a test browser reaches the server at.
func testOrigins() []string { return []string{"https://grelot.example"} }

// testVersion is the build version a test Server answers.
const testVersion = "v2.0.0"

// newServer answers a Server over fresh fakes, and h holding them; tasks
// is nil outside the fixture build.
func newServer(tasks Tasks, now time.Time) (*Server, *harness) {
	idents := newIdentities()
	agt := newAgents()
	agt.ids = idents
	msg := &fakeMessages{now: now, ids: idents}
	agt.msg = msg
	h := &harness{ids: idents, msg: msg, res: &fakeReservations{ids: idents, parents: map[ids.Identity]ids.Identity{6: 2}}, agt: agt, wakes: newWakes(), hooks: &fakeHooks{}}
	s := New(&Config{
		Stores: Stores{
			Identities: h.ids, Messages: h.msg, Reservations: h.res, Tasks: tasks,
			Agents: h.agt, Wakes: h.wakes, Hooks: h.hooks, Stats: fakeStats{},
		},
		Now:     func() time.Time { return now },
		Version: testVersion,
	})
	return s, h
}

// serving builds h's API over s.
func (h *harness) serving(t testing.TB, s *Server) *harness {
	t.Helper()
	var err error
	if h.api, err = s.API(testGuard{}, testOrigins, testOptions(t)...); err != nil {
		t.Fatalf("API: %v", err)
	}
	h.handler = h.api
	return h
}

func newHarness(t testing.TB) *harness {
	t.Helper()
	s, h := newServer(nil, fakeNow)
	return h.serving(t, s)
}

// testTag is the fake stores' tag at revision rev, under one open.
func testTag(rev uint64) string { return "open1." + strconv.FormatUint(rev, 10) }

// nextTag is the tag one revision past tag.
func nextTag(tag string) string {
	rev, _ := strconv.ParseUint(strings.TrimPrefix(tag, "open1."), 10, 64)
	return testTag(rev + 1)
}

// fakeAgents keeps identities and delegate links in memory: the session
// s-ada is registered as ada (2); a link is spent once, by its parent's
// bound key.
type fakeAgents struct {
	mu          sync.Mutex
	ids         *fakeIdentities
	links       map[store.LinkHash]ids.Identity
	grants      []store.Grant
	regs        []store.Registration
	rows        []store.Identity
	held        map[ids.Name]string
	servesLinks bool
	me          meFake
	// msg answers each identity's last read.
	msg *fakeMessages
}

func newAgents() *fakeAgents {
	return &fakeAgents{
		links: map[store.LinkHash]ids.Identity{}, servesLinks: true, me: newMeFake(),
		held: map[ids.Name]string{"bob": reasonLive, "cyd": reasonDormant, "dee": reasonOldName, "eve": reasonRetired},
		rows: []store.Identity{{ID: 2, Name: "ada", KeyID: "k1", Generation: 1, Tag: testTag(1), Created: time.Unix(0, 0).UTC()}},
	}
}

func (f *fakeAgents) Delegate(_ context.Context, g *store.Grant) (store.Link, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.servesLinks {
		return store.Link{}, store.ErrDelegateLinksUnserved
	}
	if g.Label == "taken" {
		return store.Link{}, &store.NameHeldError{Name: "ada/taken", Reason: reasonRetired}
	}
	f.grants = append(f.grants, *g)
	f.links[g.Link] = g.Parent
	return store.Link{Handle: ids.Handle("ada/" + g.Label), Expires: time.Unix(1000, 0).UTC().Add(g.TTL)}, nil
}

func (f *fakeAgents) Register(_ context.Context, r *store.Registration) (store.Registered, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.regs = append(f.regs, *r)
	if r.Session == "test:s-ada" {
		return store.Registered{Identity: f.answer(f.rows[0]), Existing: true}, nil
	}
	if h, ok := f.held[r.Name]; ok && (h != reasonLive || !r.TakeOver) {
		return store.Registered{}, &store.NameHeldError{Name: r.Name, Reason: h}
	}
	var parent ids.Identity
	if r.Link != nil {
		p, ok := f.links[*r.Link]
		if !ok || r.KeyID != f.keyOf(p) {
			return store.Registered{}, store.ErrNotFound
		}
		delete(f.links, *r.Link)
		parent = p
		for _, g := range f.grants {
			if g.Link == *r.Link {
				r.Name = ids.Name(string(f.ids.names[p]) + "/" + string(g.Label))
			}
		}
	}
	id := store.Identity{
		ID: ids.Identity(10 + len(f.rows)), Name: r.Name, KeyID: r.KeyID, Generation: 1, Parent: parent,
		Tag: testTag(1), Paths: r.Paths, Description: r.Description,
	}
	f.rows = append(f.rows, id)
	f.ids.acts[binding{r.KeyID, r.Session}] = id.ID
	return store.Registered{Identity: f.answer(id)}, nil
}

// answer is the write answer id with its parent's name, as a store reads
// it inside the write; the caller holds f.mu.
func (f *fakeAgents) answer(id store.Identity) store.Identity {
	id.Names = f.ids.named(id.Identities()...)
	return id
}

func (f *fakeAgents) keyOf(id ids.Identity) string {
	for i := range f.rows {
		if f.rows[i].ID == id {
			return f.rows[i].KeyID
		}
	}
	return ""
}

func (f *fakeAgents) Identities(_ context.Context, w store.Window) (store.Page[store.Identity], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return pageOf(slices.Clone(f.rows), w, func(i store.Identity) uint64 { return uint64(i.ID) }), nil
}

func (f *fakeAgents) Transfer(_ context.Context, tag string, t *store.Transfer) (store.Identity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, _, ok := f.ids.resolve(t.Name, true)
	switch {
	case !ok:
		return store.Identity{}, &store.UnknownNameError{Name: t.Name}
	case id != t.ID:
		return store.Identity{}, store.ErrNameMismatch
	case strings.Contains(string(t.Name), "/"):
		return store.Identity{}, store.ErrDelegateTransfer
	}
	row := &f.rows[0]
	if t.ID != row.ID || tag != row.Tag || t.Generation != row.Generation || t.OldKey != row.KeyID {
		return store.Identity{}, store.ErrStale
	}
	for b, id := range f.ids.acts {
		if id == t.ID && b.key == t.OldKey {
			delete(f.ids.acts, b)
			f.ids.acts[binding{t.NewKey, b.session}] = id
		}
	}
	row.KeyID, row.Tag = t.NewKey, nextTag(row.Tag)
	return f.answer(*row), nil
}

// fakeWakes records each watch and sends a wake to who's open watches.
type fakeWakes struct {
	mu      sync.Mutex
	watches map[ids.Identity]map[*chan struct{}]bool
	watched chan ids.Identity
}

func newWakes() *fakeWakes {
	return &fakeWakes{watches: map[ids.Identity]map[*chan struct{}]bool{}, watched: make(chan ids.Identity, 16)}
}

func (f *fakeWakes) Watch(who ids.Identity) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	f.mu.Lock()
	if f.watches[who] == nil {
		f.watches[who] = map[*chan struct{}]bool{}
	}
	f.watches[who][&ch] = true
	f.mu.Unlock()
	f.watched <- who
	return ch, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.watches[who], &ch)
	}
}

// wake sends to every open watch of who, as a commit that woke who does.
func (f *fakeWakes) wake(who ids.Identity) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for ch := range f.watches[who] {
		select {
		case *ch <- struct{}{}:
		default:
		}
	}
}

// fakeStats answers posts on each day of the span: day i has i path
// posts, and only the first day has a direct post.
type fakeStats struct{}

func (fakeStats) DailyPosts(_ context.Context, from time.Time, days int, _ ids.Identity) (store.Daily[rule.ThreadKind], error) {
	dp := store.Daily[rule.ThreadKind]{ByKind: map[rule.ThreadKind][]int64{"path": make([]int64, days), "direct": {1}}}
	for i := range days {
		dp.Days = append(dp.Days, from.AddDate(0, 0, i))
		dp.ByKind["path"][i] = int64(i)
	}
	return dp, nil
}

// The callers the tests act as: ada and bob through their keys, and
// the owner's session as @user.
const (
	asAda  = "key k1|test:s-ada"
	asBob  = "key k2|test:s-bob"
	asUser = "session u1|"
)

// call serves method target as who (one of the as* callers) with body.
func (h *harness) call(t testing.TB, who, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	p, session, _ := strings.Cut(who, "|")
	return h.serve(req(t, method, target, p, session, body))
}

// update serves a POST to an update row carrying If-Match: tag.
func (h *harness) update(t testing.TB, who, target, tag string, body any) *httptest.ResponseRecorder {
	t.Helper()
	p, session, _ := strings.Cut(who, "|")
	r := req(t, http.MethodPost, target, p, session, body)
	r.Header.Set("If-Match", `"`+tag+`"`)
	return h.serve(r)
}

// create posts body to /api/tasks as ada and answers the created row.
func (h *harness) create(t testing.TB, body map[string]any) TaskRow {
	t.Helper()
	if body["path"] == nil {
		body["path"] = "/workspace/grelot"
	}
	rec := h.call(t, asAda, http.MethodPost, "/api/tasks", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %v: %d %s", body, rec.Code, rec.Body)
	}
	return decode[TaskRow](t, rec)
}

// taskURL is task id's row path, with verb its action row's.
func taskURL(id wire.TaskID, verb string) string {
	u := "/api/tasks/" + strconv.FormatInt(int64(id), 10)
	if verb == "" {
		return u
	}
	return u + "/" + verb
}

// wantCode checks rec is a refusal with status and code.
func wantCode(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) httpwire.Envelope {
	t.Helper()
	env := envelope(t, rec)
	if rec.Code != status || string(env.Code) != code {
		t.Errorf("answer %d %s (%s), want %d %s", rec.Code, env.Code, env.Message, status, code)
	}
	return env
}

// req builds a request as principal p ("key k1", "session s1" or ""),
// acting as session, with a JSON body when body is not nil.
func req(t testing.TB, method, target, p, session string, body any) *http.Request {
	t.Helper()
	var r *http.Request
	if body == nil {
		r = httptest.NewRequestWithContext(t.Context(), method, target, http.NoBody)
	} else {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = httptest.NewRequestWithContext(t.Context(), method, target, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
	}
	if p != "" {
		r.Header.Set("Principal", p)
	}
	// A session's write names the account it was built for (httpwire's
	// Account-Expect), as the web UI's client sends it.
	if f := strings.Fields(p); len(f) > 1 && f[0] == "session" && method != http.MethodGet {
		r.Header.Set("Account-Expect", strconv.Quote(testHint(f[1])))
	}
	if session != "" {
		r.Header.Set(wire.HeaderSession, session)
	}
	return r
}

// serve answers r through h's API.
func (h *harness) serve(r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, r)
	return rec
}

// envelope decodes a refusal's body, failing t on a field whose path or
// code is outside errcode's grammar; a refusal of the body's root names
// the empty path.
func envelope(t testing.TB, rec *httptest.ResponseRecorder) httpwire.Envelope {
	t.Helper()
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("envelope of %d %s: %v", rec.Code, rec.Body, err)
	}
	for _, f := range env.Fields {
		if f.Path != "" && !(errcode.Field{Path: f.Path, Code: f.Code}).Valid() {
			t.Errorf("%s refusal field %q code %q is outside errcode's grammar", env.Code, f.Path, f.Code)
		}
	}
	return env
}

// decode decodes a success body into a T.
func decode[T any](t testing.TB, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %d %s: %v", rec.Code, rec.Body, err)
	}
	return v
}

type noWakes struct{}

func (noWakes) Watch(ids.Identity) (wake <-chan struct{}, stop func()) { return nil, func() {} }
