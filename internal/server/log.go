//go:build linux

package server

import (
	"context"
	"errors"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// The ways by which an agent is woken.
const (
	viaWatcher = "watcher"
	viaPush    = "push"  // the server called the tool
	viaHook    = "hook"  // the turn that would have ended goes on
	viaInbox   = "inbox" // it held its inbox open

	attemptFirst  = "first"
	attemptRepeat = "repeat"
)

// rowPost is the call that posts something.
const rowPost = "items.create"

// What an item is, in one word.
const (
	labelKind    = "kind"
	labelState   = "state"
	labelReason  = "reason"
	kindMessage  = "message"
	kindAnswer   = "answer"
	kindQuestion = "question"
	kindWork     = "work"
	kindDocument = "document"
)

// userName is the user, where agents have a name.
const userName = "user"

// happened writes a line for a call that has done something. What the time brings and what a name does is logged by the store. None
// of its fields is a title, a text, an answer or a value that somebody wrote.
func (s *Server) happened(ctx context.Context, r *row, me *caller, answer any) {
	switch a := answer.(type) {
	case httpwire.Status[wire.Posted]:
		s.posted(ctx, r, me, &a.Body)
	case wire.Posted:
		s.posted(ctx, r, me, &a)
	case wire.Taken:
		if a.Item != nil {
			s.posted(ctx, r, me, &wire.Posted{Item: *a.Item})
		}
	}
}

// itemEvent is what a call does with an item, as the log has it.
type itemEvent struct{ name string }

var (
	itemPosted    = itemEvent{name: "items.item.posted"}
	itemChanged   = itemEvent{name: "items.item.changed"}
	itemDropped   = itemEvent{name: "items.item.dropped"}
	itemTakenBack = itemEvent{name: "items.item.taken_back"}
	itemFinished  = itemEvent{name: "items.item.finished"}
	itemTaken     = itemEvent{name: "items.item.taken"}
	itemGiven     = itemEvent{name: "items.item.given"}
	itemFreed     = itemEvent{name: "items.item.freed"}
)

// itemEvents are the calls that do something with an item.
var itemEvents = map[string]itemEvent{
	rowPost: itemPosted, "items.save": itemChanged, "items.drop": itemDropped, "items.done": itemFinished, "items.take": itemTaken, "items.free.take": itemTaken, "items.give": itemGiven,
}

func (s *Server) posted(ctx context.Context, r *row, me *caller, p *wire.Posted) {
	i := &p.Item
	var event itemEvent
	event = itemEvents[r.Name]
	switch {
	case p.Again: // it was logged before
		s.numbers.replayed.Inc()
		return
	case event.name == "" || me.already:
		return
	case event == itemPosted:
		s.numbers.posts.Inc(itemKind(i))
	case i.TakenBack && event == itemDropped:
		event = itemTakenBack
	case i.Owner == "" && event == itemGiven:
		event = itemFreed
	}
	fields := []any{"agent", me.name(), "item_id", i.ID, labelKind, itemKind(i)}
	add := func(is bool, name string, v any) {
		if is {
			fields = append(fields, name, v)
		}
	}
	add(i.Path != "", "path", i.Path)
	add(i.Everyone, "everyone", true)
	add(len(i.To) > 0, "to", i.To)
	add(i.In != 0, "root_id", i.Root)
	add(i.Answers != 0, "answers_id", i.Answers)
	add(i.State != "", "state", i.State)
	add(i.Owner != "", "owner", i.Owner)
	add(len(p.Parts) > 0, "parts", len(p.Parts))
	add(len(p.Finished) > 0, "finished_ids", p.Finished)
	s.log.InfoContext(ctx, event.name, append(fields, "woken", len(p.Woken), "quiet", p.Quiet, "asleep", len(p.CannotBeWoken))...)
}

// itemKind is what an item is, in one word.
func itemKind(i *wire.Item) string {
	switch {
	case i.Document:
		return kindDocument
	case i.State != "":
		return kindWork
	case i.Question != nil:
		return kindQuestion
	case i.Answers != 0:
		return kindAnswer
	}
	return kindMessage
}

// name is who calls, as others see it.
func (c *caller) name() string {
	switch {
	case c.helper != "":
		return c.as.Name + "/" + c.helper
	case c.as.Name == "":
		return userName
	}
	return c.as.Name
}

// refused counts a post that was refused, and writes a line for it and for a call that was not done since there were too many or since
// the store takes nothing new.
func (s *Server) refused(ctx context.Context, call string, me *caller, err error) {
	var code errcode.Code
	if e, is := errors.AsType[*httpwire.Error](err); is {
		code = e.Code
	} else if e, is := errors.AsType[*store.Error](err); is {
		code = e.Code
	} else if errors.Is(err, sqlitestore.ErrFull) {
		code = codeFull
	}
	reason := ""
	if call == rowPost {
		reason = map[errcode.Code]string{codeTooMany: refusedRate, codeFull: refusedFull, store.CannotRead: refusedScope, store.NoItem: refusedScope}[code]
	}
	if reason != "" {
		s.numbers.refused.Inc(reason)
	}
	if reason != "" || code == codeTooMany || code == codeFull || code == httpwire.CodeHeldLimit {
		s.log.InfoContext(ctx, "calls.call.refused", "call", call, "code", code, "agent", me.as.Name, "machine", me.machine)
	}
}

// keyRate is the limit for each machine. The library refuses by it before any handler runs.
type keyRate struct {
	httpwire.KeyLimiter
	s *Server
}

// Take is that of the limit.
func (k keyRate) Take(key string) (wait time.Duration, ok bool) {
	wait, ok = k.KeyLimiter.Take(key)
	if !ok {
		k.s.log.Info("calls.call.refused", "code", httpwire.CodeRateLimited, "key", key)
	}
	return wait, ok
}

// nudged counts and writes a line for an agent that was woken: by which way, whether it is the first time for the same, and for what.
func (s *Server) nudged(ctx context.Context, on store.Session, via string, again bool) {
	c, err := s.store.Cause(ctx, on)
	if err != nil {
		s.noted(ctx, err)
		return
	}
	attempt, delay := map[bool]string{false: attemptFirst, true: attemptRepeat}[again], s.now().Sub(c.Oldest).Seconds()
	s.log.InfoContext(ctx, "agents.agent.woken", "agent", c.Name, "via", via, "attempt", attempt, "new", c.News, "item_id", c.Item, "delay_seconds", delay)
	s.numbers.nudges.Inc(via, attempt)
	s.numbers.delay.Observe(delay, via)
}

// sectionSaved notes for [Server.landed] which fields of a section somebody has changed. next runs before that.
func sectionSaved[T any](s *Server, name string, next func(context.Context, *sqlitestore.Tx) error) func(context.Context, *sqlitestore.Tx, settings.Stored[T]) error {
	return func(ctx context.Context, tx *sqlitestore.Tx, st settings.Stored[T]) error {
		if len(st.Changed) > 0 {
			me := s.callerOf(ctx)
			me.saved = append(me.saved, savedSection{name, st.Changed})
		}
		if next == nil {
			return nil
		}
		return next(ctx, tx)
	}
}

type savedSection struct {
	name   string
	fields []string
}

// landed runs once a save of the settings is on the disk.
func (s *Server) landed(ctx context.Context) error {
	me := s.callerOf(ctx)
	for _, section := range me.saved {
		s.log.InfoContext(ctx, "settings.section.saved", "section", section.name, "fields", section.fields, "by", s.whoSaves(ctx))
	}
	me.saved = nil
	return s.takeOver(ctx)
}
