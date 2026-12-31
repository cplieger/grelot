//go:build linux

package server

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

func newsRows() []row {
	return []row{
		answers(row{
			agents: true, Name: "inbox.get", Method: http.MethodGet, Path: "/inbox", Held: true, Summary: "Read what is new",
			Description: explained("Gives what is new for the agent, what woke it first. It counts as read when the page is confirmed, and comes again until then. With wait_ms the call stays open until something is new that wakes, and the agent can be woken as long as such calls follow each other.",
				"`wait_ms`: how long to hold the call open, at most 55 seconds.",
				"`bytes`: how much to give at most, 24,000 when it is left out. One item comes whole, however long it is.",
				"`limit`: how many items to give at most, 1 to 100. The bytes count as well.",
				"`again`: true for the last page that was confirmed, once more.",
				"`news`: each `item`, `why` it came and whether it `woke` the agent.",
				"`page`: what to confirm it with, left out when nothing is new or with `again`.",
				"`left`: how much the page had no room for (`new`), and how much of that wakes (`waking`).",
			),
			Codes: []errcode.Code{codeEnded, codeStops},
		}, (*Server).inbox),
		answers(row{
			agents: true, Name: "inbox.read", Method: http.MethodPost, Path: "/inbox/read", Summary: "Confirm a page of the inbox",
			Description: explained("Marks as read what the page gave out, and nothing that has changed since. Only the agent that it was given to can do that. Sent twice it changes nothing more.",
				"`page`: the word that came with the page. Send it once the agent has seen the page.",
			),
			Codes: []errcode.Code{httpwire.CodeInvalidBody, store.Restored},
		}, (*Server).read),
		answers(row{
			agents: true, Name: "follows.add", Method: http.MethodPost, Path: "/follows/add", Summary: "Follow a path or an item",
			Description: explained("What is new there wakes the agent from now on. Sent twice it changes nothing more.",
				"`path`, `item`: a path with all below it, or the number of an item. Just one is given.",
			),
			Codes: []errcode.Code{httpwire.CodeInvalidBody, store.NoItem},
		}, (*Server).follow),
		answers(row{
			agents: true, Name: "follows.delete", Method: http.MethodDelete, Path: "/follows", Summary: "Stop following",
			Description: explained("What is new at a path where the agent works still comes, without waking it.",
				"`path`, `item`: the one to follow no longer, as it was given.",
			),
			Codes: []errcode.Code{httpwire.CodeBadQuery, store.NotFollowed},
		}, (*Server).unfollow),
	}
}

// inboxBytes is how much of an inbox is given out when nobody says how much.
const inboxBytes = 24_000

func (s *Server) inbox(ctx context.Context, me *caller, c call[none, wire.InboxQuery, none]) (wire.Inbox, error) {
	q := c.Query
	if q.Again {
		in, err := s.store.Again(ctx, me.as.ID)
		s.unarmed(me, &in)
		return inboxOf(&in), err
	}
	slept := false
	if q.WaitMS > 0 {
		defer s.sessions.holds(me.on)() // until the page is noted as given out
		_, err := s.store.Reachable(ctx, me.on)
		s.noted(ctx, err)
		if slept, err = s.untilWaking(ctx, me, time.Duration(q.WaitMS)*time.Millisecond); err != nil {
			return wire.Inbox{}, err
		}
	}
	first := s.sessions.gave(me.on, true) // before the store lets the next wake go out
	in, err := s.store.Inbox(ctx, me.as.ID, store.Most{Bytes: cmp.Or(int(q.Bytes), inboxBytes), Items: int(q.Limit)})
	if q.WaitMS > 0 && err == nil {
		err = s.still(ctx, me)
	}
	if err != nil {
		s.sessions.gave(me.on, false)
		return wire.Inbox{}, err
	}
	s.unarmed(me, &in)
	out := inboxOf(&in)
	if len(in.Entries) == 0 {
		s.sessions.gave(me.on, false)
		return out, err
	}
	if slept && first && in.Entries[0].Wakes {
		s.nudged(ctx, me.on, viaInbox, false)
	}
	out.Page = pageOf(in.Given)
	return out, nil
}

// unarmed notes that the store could not let the next wake come with an inbox.
func (s *Server) unarmed(me *caller, in *store.Inbox) {
	if in.Unarmed {
		s.sessions.rearm(me.on, s.now())
	}
}

func (s *Server) read(ctx context.Context, me *caller, c call[none, none, wire.Read]) (wire.Said, error) {
	given, ok := givenBy(string(c.Body.Page))
	if !ok {
		return wire.Said{}, &httpwire.Error{Code: httpwire.CodeInvalidBody, Fields: []errcode.Field{{Path: "page", Code: errcode.FieldMalformed}}}
	}
	err := s.store.Printed(ctx, me.on, given)
	if err == nil {
		s.sessions.gave(me.on, false)
	}
	return wire.Said{}, err
}

func (s *Server) follow(ctx context.Context, me *caller, c call[none, none, wire.Spot]) (out wire.Following, err error) {
	if out, err = s.following(ctx, me, s.store.Follow(ctx, me.as.ID, spotOf(c.Body))); err == nil && c.Body.Path != "" {
		out.Nothing, err = s.store.Nothing(ctx, string(c.Body.Path))
	}
	return out, err
}

func (s *Server) unfollow(ctx context.Context, me *caller, c call[none, wire.Spot, none]) (wire.Following, error) {
	return s.following(ctx, me, s.store.Unfollow(ctx, me.as.ID, spotOf(c.Query)))
}

func (s *Server) following(ctx context.Context, me *caller, err error) (wire.Following, error) {
	if err == nil {
		me.as, err = s.store.Caller(ctx, me.on)
	}
	return wire.Following{Follows: spotsOf(&me.as), Paths: me.as.Paths}, err
}

func spotOf(s wire.Spot) store.Spot { return store.Spot{Path: string(s.Path), Item: int64(s.Item)} }

func inboxOf(in *store.Inbox) wire.Inbox {
	out := wire.Inbox{Left: wire.Left{New: wire.Count(in.Left.Waking + in.Left.Quiet), Waking: wire.Count(in.Left.Waking)}}
	for i := range in.Entries {
		e := &in.Entries[i]
		out.News = append(out.News, wire.News{Item: itemOf(&e.Item), Why: wire.Why(e.Why), Woke: e.Wakes})
	}
	return out
}

// pageOf writes what a page gave out as one word, and givenBy reads it.
func pageOf(g store.Given) string {
	return fmt.Sprintf("%s-%d-%d-%d-%d", g.Mark, g.Agent, g.Page, g.Waking, g.Quiet)
}

func givenBy(page string) (g store.Given, ok bool) {
	mark, n, ok := numbered(page, 4)
	if !ok {
		return g, false
	}
	return store.Given{Mark: mark, Agent: n[0], Page: n[1], Waking: n[2], Quiet: n[3]}, true
}

// numbered reads a mark of the store with this many numbers behind it.
func numbered(word string, count int) (mark string, n []int64, ok bool) {
	parts := strings.Split(word, "-")
	if len(parts) != count+1 {
		return "", nil, false
	}
	for _, p := range parts[1:] {
		v, err := strconv.ParseInt(p, 10, 64)
		if err != nil || v < 0 {
			return "", nil, false
		}
		n = append(n, v)
	}
	return parts[0], n, true
}
