//go:build !windows

package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/cplieger/go/textsafe"
	"github.com/cplieger/grelot/internal/obs"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// postsPerMinute is the post limit of one identity, a delegate's posts
// counted as its parent's.
const postsPerMinute = 30

// announce is the target word of an announcement and its thread kind.
const announce = "announce"

// logTextCap caps each client text a log line carries.
const logTextCap = 4 << 10

// post is POST /v1/posts.
func (s *Server) post(r *http.Request, c store.Caller, k store.Keyed) (status int, body any, err error) {
	var req wire.PostRequest
	if derr := decode(r, &req); derr != nil {
		return 0, nil, derr
	}
	to, kind, err := postTarget(req.To)
	if err != nil {
		return 0, nil, err
	}
	notify, err := notifyRead(req.NotifyRead)
	if err != nil {
		return 0, nil, err
	}
	if req.ByMS != nil {
		notify.By = durationMS(*req.ByMS)
	}
	ctx := r.Context()
	// A re-send answers its first result before the rate limit counts it,
	// so an empty bucket never turns a committed post into a 429.
	switch first, found, rerr := s.store.ReplayPost(ctx, k); {
	case rerr != nil:
		return 0, nil, rerr
	case found:
		return http.StatusCreated, postOut(&first), nil
	}
	st, serr := s.store.Status(ctx, c)
	key, sender := st.Identity.ID, st.Identity.Name
	if st.Parent != 0 {
		key = st.Parent
	}
	replayed := false
	if serr == nil {
		at, retry, ok := s.posts.take(key, s.now())
		if !ok {
			s.refusedPost(obs.RefusedRateLimited, sender)
			return 0, nil, &apiError{
				status: http.StatusTooManyRequests, code: "rate_limited", retryAfter: retry,
				msg: "over " + strconv.Itoa(postsPerMinute) + " posts a minute from this identity and its delegates: post again in " + retry.String(),
			}
		}
		defer func() {
			if err != nil || replayed {
				s.posts.give(key, at)
			}
		}()
	}
	posting := &store.Posting{Where: whereOf(req.Where), Caller: c, Subject: req.Subject, Body: req.Body, To: to, NotifyRead: notify}
	if f := req.Identity; f != nil {
		posting.Fields = store.Fields{Name: f.Name, Description: f.Description, Paths: f.Paths}
	}
	got, replayed, err := s.store.Post(ctx, k, posting)
	switch {
	case err != nil:
		s.postRefused(err, sender)
		return 0, nil, err
	case !replayed:
		key := bearer(r)
		s.log.Info("message posted", "thread_kind", kind, "path", s.redact(to.Path, key), "to", to.Agent, "sender", got.Identity.Name,
			"message", got.Message, "recipients", got.Delivered, "woken", got.Delivered-got.Quiet, "same_environment", got.SameEnvironment,
			"other", got.Other, "subject", s.redact(req.Subject, key), "body", s.redact(req.Body, key))
	}
	return http.StatusCreated, postOut(&got), nil
}

// userPost is POST /v1/posts for the person, posting as @user: the
// members only an agent identity has are refused, one field error each.
func (s *Server) userPost(r *http.Request, k store.Keyed) (body any, err error) {
	var req wire.PostRequest
	if derr := decode(r, &req); derr != nil {
		return nil, derr
	}
	var only []wire.FieldError
	for _, m := range []struct {
		name string
		sent bool
	}{
		{"identity", req.Identity != nil},
		{"where", req.Where != nil},
		{"notify_read", len(req.NotifyRead) > 0 && string(req.NotifyRead) != "null"},
		{"by_ms", req.ByMS != nil},
	} {
		if m.sent {
			only = append(only, wire.FieldError{Field: m.name, Code: wire.FieldAgentOnly})
		}
	}
	if len(only) > 0 {
		return nil, fieldRefusal("identity, where, notify_read and by_ms are an agent's alone: drop them to post as @user", only...)
	}
	to, kind, err := postTarget(req.To)
	if err != nil {
		return nil, err
	}
	switch first, found, rerr := s.store.ReplayPost(r.Context(), k); {
	case rerr != nil:
		return nil, rerr
	case found:
		return userPostOut(&first), nil
	}
	got, replayed, err := s.store.Post(r.Context(), k, &store.Posting{Caller: ownerUser, Subject: req.Subject, Body: req.Body, To: to})
	switch {
	case err != nil:
		return nil, err
	case !replayed:
		key := bearer(r)
		s.log.Info("message posted", "thread_kind", kind, "path", s.redact(to.Path, key), "to", to.Agent, "sender", "user",
			"message", got.Message, "recipients", got.Delivered, "subject", s.redact(req.Subject, key), "body", s.redact(req.Body, key))
	}
	return userPostOut(&got), nil
}

// userPostOut is @user's Posted, which carries no identity and no notices:
// each notice is advice for an agent sender.
func userPostOut(got *store.Posted) wire.Posted {
	out := postOut(got)
	out.Identity, out.Notices = nil, []string{}
	return out
}

func postOut(got *store.Posted) wire.Posted {
	id := identityOut(&got.Identity)
	return wire.Posted{
		Notices: nonNil(got.Notices), Identity: &id, Message: got.Message, Thread: got.Thread,
		Recipients: wire.Recipients{
			Woken: got.Woken, Total: got.Delivered, SameEnvironment: got.SameEnvironment, Other: got.Other, Quiet: got.Quiet,
		},
	}
}

// postRefused logs and counts a post the store refused for its scope, and
// counts one refused for a full store.
func (s *Server) postRefused(err error, sender string) {
	se, ok := errors.AsType[*store.Error](err)
	switch {
	case !ok:
	case se.Kind == store.KindForbidden:
		s.refusedPost(obs.RefusedScope, sender)
		s.log.Info("post refused", "sender", sender, "rule", s.redact(se.Msg))
	case se.Kind == store.KindFull:
		s.refusedPost(obs.RefusedStoreFull, sender)
	}
}

// refusedPost counts a post refused for reason and records it as an event.
func (s *Server) refusedPost(reason, sender string) {
	s.metrics.PostsRefused.Inc(reason)
	s.metrics.Events.Add(obs.Event{At: s.now(), Kind: obs.EventPostRefused, Detail: reason, Agent: sender})
}

// postTarget reads to, which names exactly one of announce, a path and an
// agent.
func postTarget(t wire.PostTarget) (store.Target, string, error) {
	n := 0
	for _, set := range []bool{t.Announce, t.Path != "", t.Agent != ""} {
		if set {
			n++
		}
	}
	if n != 1 {
		return store.Target{}, "", fieldRefusal(`to must be one of {"announce": true}, {"path": <path>} and {"agent": <name>}`,
			wire.FieldError{Field: "to", Code: wire.FieldOneOf, Allowed: []string{"announce", "path", "agent"}})
	}
	switch {
	case t.Announce:
		return store.Target{Announce: true}, announce, nil
	case t.Path != "":
		return store.Target{Path: t.Path}, "path", nil
	}
	return store.Target{Agent: t.Agent}, "direct", nil
}

// notifyRead reads notify_read: absent, "all", or a list of names.
func notifyRead(raw json.RawMessage) (store.NotifyRead, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return store.NotifyRead{}, nil
	}
	var word string
	if json.Unmarshal(raw, &word) == nil && word == "all" {
		return store.NotifyRead{All: true}, nil
	}
	var names []string
	if err := json.Unmarshal(raw, &names); err != nil || len(names) == 0 {
		return store.NotifyRead{}, badRequest(`notify_read must be "all" or a list of recipient names`)
	}
	return store.NotifyRead{Names: names}, nil
}

// redact makes client text fit a log line: one line, at most logTextCap
// bytes, with every door secret and each of more cut out.
func (s *Server) redact(text string, more ...string) string {
	needles := append(slices.Clip(s.needles), slices.DeleteFunc(more, func(m string) bool { return m == "" })...)
	out, _ := textsafe.RedactSingleLineCapped(text, logTextCap, "…", needles...)
	return out
}

// postLimit counts each identity's posts over the last minute, in memory.
type postLimit struct {
	m  map[uint64][]time.Time
	mu sync.Mutex
}

func newPostLimit() *postLimit { return &postLimit{m: map[uint64][]time.Time{}} }

// take admits one post of key at now, returning the instant it recorded
// for give; refused, it returns how long until the oldest post counted
// leaves the minute.
func (p *postLimit) take(key uint64, now time.Time) (at time.Time, retry time.Duration, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	times := p.m[key]
	for len(times) > 0 && !times[0].After(now.Add(-time.Minute)) {
		times = times[1:]
	}
	if len(times) >= postsPerMinute {
		p.m[key] = times
		return time.Time{}, retryAfter(times[0].Add(time.Minute).Sub(now)), false
	}
	p.m[key] = append(times, now)
	return now, 0, true
}

// prune drops every key whose posts have all left the minute.
func (p *postLimit) prune(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, times := range p.m {
		if !times[len(times)-1].After(now.Add(-time.Minute)) {
			delete(p.m, key)
		}
	}
}

// give takes back the post take recorded at at, for a post the store
// refused.
func (p *postLimit) give(key uint64, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	times := p.m[key]
	for i, v := range slices.Backward(times) {
		if v.Equal(at) {
			times = append(times[:i], times[i+1:]...)
			break
		}
	}
	if len(times) == 0 {
		delete(p.m, key)
		return
	}
	p.m[key] = times
}

// retryAfter is d rounded up to whole seconds with a 1 s floor, so a client
// that waits the Retry-After it was sent is admitted (RFC 9110 section 10.2.3).
func retryAfter(d time.Duration) time.Duration {
	if r := d.Truncate(time.Second); r < d {
		d = r + time.Second
	}
	return max(time.Second, d)
}
