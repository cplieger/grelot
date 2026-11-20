//go:build !windows

package server

import (
	"net/http"
	"strings"

	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

func entriesOut(es []store.Entry) []wire.Entry {
	out := make([]wire.Entry, 0, len(es))
	for i := range es {
		e := &es[i]
		out = append(out, wire.Entry{
			PostedAt: e.PostedAt.UTC(), Written: e.Written.UTC(), ReadAt: e.ReadAt.UTC(),
			Kind: e.Kind, Subject: e.Subject, Body: e.Body, Text: e.Text,
			ThreadPath: e.ThreadPath, Matched: e.Matched, From: e.From, Host: e.Host, OS: e.OS, Arch: e.Arch,
			Relation: e.Relation, Via: e.Via, Seq: e.Seq, Message: e.Message, Thread: e.Thread,
			Wake: e.Wake, Truncated: e.Truncated,
		})
		if e.Conversation.ID == 0 {
			continue
		}
		w := &out[len(out)-1]
		th := wireThread(&e.Conversation)
		w.Conversation, w.FromKind = &th, wire.SenderAgent
		if e.FromUser {
			w.FromKind = wire.SenderUser
		}
		if e.Read != nil {
			w.Read = &wire.ReadCount{Read: e.Read.Read, Total: e.Read.Recipients}
		}
	}
	return out
}

// inbox is GET /v1/inbox: the oldest unread entries, which it marks
// nothing; the client acks what it printed. With wait_ms it is the in-turn
// wait.
func (s *Server) inbox(r *http.Request, c store.Caller, _ store.Keyed) (status int, body any, err error) {
	p := pagingOf(r)
	q := store.InboxQuery{ReadAs: p.readAs, Limit: p.limit}
	if p.after != nil {
		if q.After, err = afterSeq(p.after); err != nil {
			return 0, nil, err
		}
	}
	iq, err := queryParams[wire.InboxQuery](r)
	if err != nil {
		return 0, nil, err
	}
	page, err := s.inTurnWait(r.Context(), c, q, durationMS(int64(iq.WaitMS)))
	if err != nil {
		return 0, nil, err
	}
	out := wire.Inbox{List: wire.List[wire.Entry]{Items: entriesOut(page.Items), Total: page.Total}, Unread: countsOut(page.Unread)}
	if n := len(page.Items); n > 0 {
		out.NextCursor, err = s.next(r, page.More, page.ReadAs, seqPosition(page.Items[n-1].Seq))
	}
	return http.StatusOK, out, err
}

// ack is POST /v1/inbox/ack, which marks read every entry up to upto.
func (s *Server) ack(r *http.Request, c store.Caller, k store.Keyed) (status int, body any, err error) {
	var req wire.AckRequest
	if derr := decode(r, &req); derr != nil {
		return 0, nil, derr
	}
	got, replayed, err := s.store.Ack(r.Context(), k, c, req.Upto)
	if err != nil {
		return 0, nil, err
	}
	if got.Count > 0 && !replayed {
		s.log.Info("inbox read", "name", got.Identity.Name, "count", got.Count,
			"oldest_delay_ms", s.now().Sub(got.Oldest).Milliseconds())
	}
	return http.StatusOK, wire.Acked{Left: countsOut(got.Left), Read: got.Read}, nil
}

// history is GET /v1/history, which reads the mailbox and moves nothing.
func (s *Server) history(r *http.Request, c store.Caller, _ store.Keyed) (status int, body any, err error) {
	hq, err := historyQuery(r)
	if err != nil {
		return 0, nil, err
	}
	p := pagingOf(r)
	hq.ReadAs, hq.Limit = p.readAs, p.limit
	if p.after != nil {
		// The sealed bound is the one page 1 resolved; an explicit since is
		// in the cursor's bound query, so it seals as itself.
		if aerr := afterHistory(p.after, &hq); aerr != nil {
			return 0, nil, aerr
		}
	}
	got, err := s.store.History(r.Context(), c, &hq)
	if err != nil {
		return 0, nil, err
	}
	out := wire.History{List: wire.List[wire.Entry]{Items: entriesOut(got.Items), Total: got.Total}}
	if len(got.Items) > 0 {
		out.NextCursor, err = s.next(r, got.More, got.ReadAs, historyPosition(got.Items[0].Key(), &got))
	}
	return http.StatusOK, out, err
}

// historyQuery reads GET /v1/history's filters.
func historyQuery(r *http.Request) (hq store.HistoryQuery, err error) {
	q, err := queryParams[wire.HistoryQuery](r)
	if err != nil {
		return hq, err
	}
	hq = store.HistoryQuery{
		Path: string(q.Path), With: strings.TrimPrefix(q.With, "@"), Grep: q.Grep,
		Since: q.Since, Until: q.Until, Thread: uint64(q.Thread),
	}
	if q.From == "@me" {
		hq.FromMe = true
	} else {
		hq.From = strings.TrimPrefix(q.From, "@")
	}
	for _, f := range []struct {
		dst  *bool
		v    wire.Flag
		name string
	}{{&hq.Announce, q.Announce, "announce"}, {&hq.Full, q.Full, "full"}, {&hq.LastRead, q.LastRead, "last_read"}} {
		if *f.dst, err = flag(f.v, f.name); err != nil {
			return hq, err
		}
	}
	return hq, nil
}

// threads is GET /v1/threads: the live path threads under path.
func (s *Server) threads(r *http.Request, c store.Caller, _ store.Keyed) (status int, body any, err error) {
	q, err := queryParams[wire.ThreadsQuery](r)
	if err != nil {
		return 0, nil, err
	}
	p := pagingOf(r)
	got, err := s.store.Threads(r.Context(), c, store.ThreadQuery{ReadAs: p.readAs, Root: string(q.Path), After: string(p.after), Limit: p.limit})
	if err != nil {
		return 0, nil, err
	}
	out := wire.Threads{List: wire.List[wire.Thread]{Items: make([]wire.Thread, 0, len(got.Items)), Total: got.Total}}
	for _, t := range got.Items {
		out.Items = append(out.Items, wire.Thread{Expires: t.Expires.UTC(), Path: t.Path, ID: t.ID})
	}
	if n := len(got.Items); n > 0 {
		out.NextCursor, err = s.next(r, got.More, got.ReadAs, []byte(got.Items[n-1].Path))
	}
	return http.StatusOK, out, err
}

// receipts is GET /v1/messages/{id}/receipts.
func (s *Server) receipts(r *http.Request, c store.Caller, _ store.Keyed) (status int, body any, err error) {
	p, err := pathParams[wire.MessageParams](r)
	if err != nil {
		return 0, nil, err
	}
	got, err := s.store.Receipts(r.Context(), c, uint64(p.ID))
	if err != nil {
		return 0, nil, err
	}
	return http.StatusOK, receiptsOut(&got), nil
}

// allReceipts is GET /v1/messages/{id}/receipts for the person: every
// recipient, each relation unknown.
func (s *Server) allReceipts(r *http.Request, _ store.Keyed) (body any, err error) {
	p, err := pathParams[wire.MessageParams](r)
	if err != nil {
		return nil, err
	}
	got, err := s.store.MessageReceipts(r.Context(), uint64(p.ID))
	if err != nil {
		return nil, err
	}
	return receiptsOut(&got), nil
}

func receiptsOut(got *store.Receipts) wire.Receipts {
	out := wire.Receipts{
		PostedAt: got.PostedAt.UTC(), Subject: got.Subject, Kind: got.Kind, Message: got.Message,
		RegisteredSince: got.RegisteredSince, Recipients: make([]wire.Receipt, 0, len(got.Recipients)),
	}
	for _, v := range got.Recipients {
		out.Recipients = append(out.Recipients, wire.Receipt{
			ReadAt: v.ReadAt.UTC(), Name: v.Name, Host: v.Host, Relation: v.Relation, State: v.State,
		})
	}
	return out
}

// follow is PUT /v1/follows?path=.
func (s *Server) follow(r *http.Request, c store.Caller, k store.Keyed) (status int, body any, err error) {
	q, err := queryParams[wire.PathQuery](r)
	if err != nil {
		return 0, nil, err
	}
	got, err := s.store.Follow(r.Context(), k, c, string(q.Path))
	if err != nil {
		return 0, nil, err
	}
	return http.StatusOK, wire.IdentityAnswer{Notices: nonNil(got.Notices), Identity: identityOut(&got.Identity)}, nil
}

// unfollow is DELETE /v1/follows?path=.
func (s *Server) unfollow(r *http.Request, c store.Caller, k store.Keyed) (status int, body any, err error) {
	q, err := queryParams[wire.PathQuery](r)
	if err != nil {
		return 0, nil, err
	}
	got, err := s.store.Unfollow(r.Context(), k, c, string(q.Path))
	if err != nil {
		return 0, nil, err
	}
	return http.StatusOK, wire.IdentityAnswer{Notices: nonNil(got.Notices), Identity: identityOut(&got.Identity)}, nil
}
