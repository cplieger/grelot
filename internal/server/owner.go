//go:build !windows

package server

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/cplieger/access"
	"github.com/cplieger/access/gate"
	"github.com/cplieger/grelot/internal/accounts"
	"github.com/cplieger/grelot/internal/auth"
	"github.com/cplieger/grelot/internal/obs"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// principal is the session or key the gate admitted r with, the zero
// principal on a public row.
func principal(r *http.Request) *access.Principal {
	p, _ := gate.Principal(r.Context())
	return &p
}

// untilSessionEnds ends a request when its session lapses, at the earlier
// of its idle and absolute deadlines, so a stream outlives no session.
func untilSessionEnds(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := principal(r)
		end := p.AbsoluteDeadline
		if !p.IdleDeadline.IsZero() && (end.IsZero() || p.IdleDeadline.Before(end)) {
			end = p.IdleDeadline
		}
		if end.IsZero() {
			next.ServeHTTP(w, r)
			return
		}
		ctx, cancel := context.WithDeadline(r.Context(), end)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

var showFilters = map[wire.Show]store.Show{
	"": store.ShowAll, wire.ShowAll: store.ShowAll, wire.ShowThreads: store.ShowThreads, wire.ShowDirect: store.ShowDirect,
}

func (s *Server) listConversations(r *http.Request, _ store.Keyed) (body any, err error) {
	q, err := queryParams[wire.ConversationsQuery](r)
	if err != nil {
		return nil, err
	}
	show, ok := showFilters[q.Kind]
	if !ok {
		return nil, fieldRefusal("kind must be all, threads or direct", wire.FieldError{
			Field: "kind", Code: wire.FieldOneOf, Allowed: []string{string(wire.ShowAll), string(wire.ShowThreads), string(wire.ShowDirect)},
		})
	}
	p := pagingOf(r)
	sq := store.ConversationsQuery{Show: show, Limit: p.limit}
	if p.after != nil {
		if sq.Before, sq.BeforeThread, err = afterConversation(p.after); err != nil {
			return nil, err
		}
	}
	page, err := s.store.Conversations(r.Context(), sq)
	if err != nil {
		return nil, err
	}
	counts := wire.ConversationCounts{Threads: page.Counts.Threads, Direct: page.Counts.Direct}
	out := wire.Conversations{
		List:   wire.List[wire.ConversationSummary]{Items: make([]wire.ConversationSummary, 0, len(page.Rows)), Total: showTotal(show, counts)},
		Counts: counts,
	}
	for i := range page.Rows {
		row := &page.Rows[i]
		out.Items = append(out.Items, wire.ConversationSummary{
			ConversationThread: wireThread(&row.ConversationThread),
			Last: wire.LastPost{
				From: row.Last.From, Subject: row.Last.Subject, Preview: row.Last.Preview, ID: row.Last.ID, At: row.Last.At.UTC(),
				Truncated: row.Last.Truncated,
			},
			Participants: row.Participants, Unread: row.Unread,
		})
	}
	out.NextCursor, err = s.next(r, page.Next != 0, 0, conversationPosition(page.Next, page.NextThread))
	return out, err
}

// showTotal is the conversations filter show lists over every page.
func showTotal(show store.Show, c wire.ConversationCounts) int {
	switch show {
	case store.ShowThreads:
		return c.Threads
	case store.ShowDirect:
		return c.Direct
	}
	return c.Threads + c.Direct
}

func (s *Server) getConversation(r *http.Request, _ store.Keyed) (body any, err error) {
	p, err := pathParams[wire.ConversationParams](r)
	if err != nil {
		return nil, err
	}
	c, err := s.store.ConversationView(r.Context(), uint64(p.ID))
	if err != nil {
		return nil, err
	}
	return wire.Conversation{
		ConversationThread: wireThread(&c.Thread), Followers: orEmpty(c.Followers), Remaining: orEmpty(c.Remaining),
	}, nil
}

func (s *Server) listConversationPosts(r *http.Request, _ store.Keyed) (body any, err error) {
	p, err := pathParams[wire.ConversationParams](r)
	if err != nil {
		return nil, err
	}
	pg := pagingOf(r)
	var before uint64
	if pg.after != nil {
		if before, err = afterSeq(pg.after); err != nil {
			return nil, err
		}
	}
	got, err := s.store.ConversationPosts(r.Context(), uint64(p.ID), before, pg.limit)
	if err != nil {
		return nil, err
	}
	out := wire.Posts{List: wire.List[wire.Post]{Items: make([]wire.Post, 0, len(got.Items)), Total: got.Total}}
	for i := range got.Items {
		out.Items = append(out.Items, wirePost(&got.Items[i]))
	}
	if len(got.Items) > 0 {
		out.NextCursor, err = s.next(r, got.More, 0, seqPosition(got.Items[0].ID))
	}
	return out, err
}

func (s *Server) markConversationRead(r *http.Request, _ store.Keyed) (body any, err error) {
	p, err := pathParams[wire.ConversationParams](r)
	if err != nil {
		return nil, err
	}
	var req wire.MarkReadRequest
	err = decode(r, &req)
	if err != nil {
		return nil, err
	}
	if req.UpTo == 0 {
		return nil, fieldRefusal("up_to must name the newest post shown", wire.FieldError{Field: "up_to", Code: wire.FieldRequired})
	}
	n, err := s.store.ReadThread(r.Context(), ownerUser, uint64(p.ID), req.UpTo)
	if err != nil {
		return nil, err
	}
	return wire.MarkedRead{Read: n}, nil
}

var statsRanges = map[wire.StatsRange]store.StatsRange{
	wire.Range6h: store.StatsRange6h, wire.Range24h: store.StatsRange24h, wire.Range72h: store.StatsRange72h,
}

func (s *Server) getStats(r *http.Request, _ store.Keyed) (body any, err error) {
	q, err := queryParams[wire.StatsQuery](r)
	if err != nil {
		return nil, err
	}
	rg, ok := statsRanges[q.Range]
	if !ok {
		return nil, fieldRefusal("range must be 6h, 24h or 72h", wire.FieldError{
			Field: "range", Code: wire.FieldOneOf, Allowed: []string{string(wire.Range6h), string(wire.Range24h), string(wire.Range72h)},
		})
	}
	rep, err := s.statsReport(r.Context(), rg)
	if err != nil {
		return nil, err
	}
	return wireStats(&rep, s.started), nil
}

func (s *Server) getSettings(*http.Request, store.Keyed) (body any, err error) {
	return wireSettings(s.auth.Settings()), nil
}

func (s *Server) putSettings(r *http.Request, _ store.Keyed) (body any, err error) {
	var req wire.SettingsRequest
	if derr := decode(r, &req); derr != nil {
		return nil, derr
	}
	m := req.Methods
	err = s.auth.PutSettings(r.Context(), principal(r), accounts.Settings{
		Revision:  req.Revision,
		Retention: durationMS(req.RetentionMS),
		Methods:   accounts.Methods{Password: m.Password, Passkeys: m.Passkeys, OIDC: m.OIDC},
	})
	if err != nil {
		return nil, settingsRefusal(err)
	}
	return wireSettings(s.auth.Settings()), nil
}

// settingsRefusal is the refusal of a settings save PutSettings refused
// with err.
func settingsRefusal(err error) error {
	var re *accounts.RangeError
	switch {
	case errors.As(err, &re):
		f := wire.FieldError{Field: "retention_ms", Code: wire.FieldOutOfRange, Min: new(re.Min.Milliseconds()), Max: new(re.Max.Milliseconds())}
		if re.Whole {
			f.Code = wire.FieldNotWholeMinutes
		}
		return fieldRefusal(re.Error(), f)
	case errors.Is(err, auth.ErrPersonReserved):
		e := refusal(wire.ErrPersonReserved, "only a signed-in person changes the sign-in methods, never a key")
		e.fields = []wire.FieldError{{Field: "methods", Code: wire.FieldPersonReserved}}
		return e
	case errors.Is(err, accounts.ErrStaleRevision):
		return refusal(wire.ErrStaleRevision, err.Error())
	case errors.Is(err, auth.ErrRecentAuth):
		return refusal(wire.ErrRecentAuthRequired, "confirm it is you (sign in again) to change the sign-in methods")
	case errors.Is(err, auth.ErrWouldLockOut):
		return refusal(wire.ErrWouldLockOut, "you would have no way to sign in: turn on another method you use first")
	}
	return err
}

func wireSettings(st auth.Settings) wire.Settings {
	m := st.Methods
	return wire.Settings{
		Revision: st.Revision, Methods: wire.Methods{Password: m.Password, Passkeys: m.Passkeys, OIDC: m.OIDC},
		RetentionMS: st.Retention.Milliseconds(), OIDCConfigured: st.OIDCConfigured,
		RetentionMinMS: accounts.MinRetention.Milliseconds(), RetentionMaxMS: accounts.MaxRetention.Milliseconds(),
	}
}

func (s *Server) getSignIn(*http.Request, store.Keyed) (body any, err error) {
	return wire.SignIn{OIDCLabel: s.auth.OIDCLabel()}, nil
}

// orEmpty answers a nil slice as an empty one, which JSON sends as [].
func orEmpty[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}

func wireThread(t *store.ConversationThread) wire.ConversationThread {
	return wire.ConversationThread{Kind: wire.ThreadKind(t.Kind), Path: t.Path, Agents: t.Agents, ID: t.ID}
}

func wirePost(p *store.ConversationPost) wire.Post {
	from := wire.SenderAgent
	if p.FromUser {
		from = wire.SenderUser
	}
	return wire.Post{
		From: p.From, FromKind: from, Subject: p.Subject, Body: p.Body, Origin: p.Origin,
		Read: wire.ReadCount{Read: p.Read, Total: p.Recipients}, ID: p.ID, Thread: p.Thread, At: p.At.UTC(),
		Unread: p.Unread,
	}
}

func wireStats(rep *statsReport, started time.Time) wire.Stats {
	w := rep.Window
	out := wire.Stats{
		Start: w.Start.UTC(), End: w.End.UTC(), BucketMS: w.Bucket.Milliseconds(), Started: started.UTC(),
		Posts:   make([]wire.PostBucket, 0, len(rep.Posts)),
		Agents:  make([]wire.AgentStats, 0, len(rep.Agents)),
		Threads: make([]wire.ThreadStats, 0, len(rep.Threads)),
		Samples: make([]wire.Sample, 0, len(rep.Samples)),
		Events:  make([]wire.Event, 0, len(rep.Events)),
		Delays: wire.DelayHistogram{
			EdgesMS: make([]int64, 0, len(rep.Delays.Edges)), Counts: orEmpty(rep.Delays.Counts),
			MedianMS: rep.Delays.Median.Milliseconds(), P95MS: rep.Delays.P95.Milliseconds(),
			Read: rep.Delays.Read, Unread: rep.Delays.Unread,
		},
		EventCounts: wire.EventCounts{
			PostRefused: rep.EventCounts[obs.EventPostRefused], PushRetry: rep.EventCounts[obs.EventPushRetry],
			PushGaveUp: rep.EventCounts[obs.EventPushGaveUp], NudgeRepeat: rep.EventCounts[obs.EventNudgeRepeat],
		},
		HeldTurns: wireHeldTurns(rep.HeldTurns),
	}
	for i, c := range rep.Posts {
		out.Posts = append(out.Posts, wire.PostBucket{
			Start: w.Start.Add(time.Duration(i) * w.Bucket).UTC(), Announce: c.Announce, Path: c.Path, Direct: c.Direct,
			Open: i == len(rep.Posts)-1,
		})
	}
	for i := range rep.Agents {
		a := &rep.Agents[i]
		times := make([]time.Time, 0, len(a.PostTimes))
		for _, t := range a.PostTimes {
			times = append(times, t.UTC())
		}
		out.Agents = append(out.Agents, wire.AgentStats{
			Name: a.Name, PostTimes: times, Posts: a.Posts, Read: a.Read, LongestWaitMS: a.LongestWait.Milliseconds(),
		})
	}
	for i := range rep.Threads {
		t := &rep.Threads[i]
		out.Threads = append(out.Threads, wire.ThreadStats{
			Thread: wireThread(&t.ConversationThread), Posts: t.Posts, Participants: t.Participants, Deliveries: t.Deliveries,
		})
	}
	for _, e := range rep.Delays.Edges {
		out.Delays.EdgesMS = append(out.Delays.EdgesMS, e.Milliseconds())
	}
	for i := range rep.Samples {
		out.Samples = append(out.Samples, wireSample(&rep.Samples[i]))
	}
	for i := range rep.Events {
		e := &rep.Events[i]
		out.Events = append(out.Events, wire.Event{Kind: wire.EventKind(e.Kind.String()), Agent: e.Agent, Detail: e.Detail, At: e.At.UTC()})
	}
	return out
}

func wireSample(sm *sample) wire.Sample {
	return wire.Sample{
		At: sm.At.UTC(), Requests: sm.Requests, Errors: sm.Errors, P95MS: sm.P95.Milliseconds(),
		Live: sm.Live, Dormant: sm.Dormant, Online: sm.Online, Unread: sm.Unread,
		OldestUnreadMS: sm.OldestUnread.Milliseconds(), Held: sm.Held, Queued: sm.Queued,
		InUseBytes: sm.InUse, MaxBytes: sm.MaxBytes, HeapBytes: sm.Heap, ResidentBytes: sm.Resident,
		Goroutines: sm.Goroutines, Counted: sm.State,
	}
}

// wireHeldTurns lists held turns most first, then by name.
func wireHeldTurns(m map[string]int) []wire.HeldTurns {
	out := make([]wire.HeldTurns, 0, len(m))
	for name, n := range m {
		out = append(out, wire.HeldTurns{Name: name, Turns: n})
	}
	slices.SortFunc(out, func(a, b wire.HeldTurns) int {
		return cmp.Or(cmp.Compare(b.Turns, a.Turns), cmp.Compare(a.Name, b.Name))
	})
	return out
}
