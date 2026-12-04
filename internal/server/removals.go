package server

import (
	"context"
	"log/slog"
	"net/http"
	"reflect"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// ThreadParams names a thread.
type ThreadParams struct {
	ID wire.ThreadID `json:"id"`
}

// removalOwner answers the message store's removal refusals as wire codes.
var removalOwner = &httpwire.Owner{
	Name: "removal",
	Sentinels: map[string]error{
		"ErrRetractClosed":  store.ErrRetractClosed,
		"ErrNotSender":      store.ErrNotSender,
		"ErrTaskThread":     store.ErrTaskThread,
		"ErrClockUnsettled": store.ErrClockUnsettled,
	},
	Codes: []httpwire.OwnerCode{
		{Err: store.ErrRetractClosed, Code: grelotCode(wire.CodeRetractClosed)},
		{Err: store.ErrNotSender, Code: grelotCode(wire.CodeNotSender)},
		{Err: store.ErrTaskThread, Code: grelotCode(wire.CodeTaskThread)},
		{Err: store.ErrClockUnsettled, Code: grelotCode(wire.CodeClockUnsettled)},
	},
}

func removalRows() []httpwire.Endpoint {
	owners := []*httpwire.Owner{storeOwner, removalOwner}
	personOnly := httpwire.Access{Class: httpwire.Session, PersonOnly: true}
	row := reflect.TypeFor[MessageRow]()
	del := func(name, path, summary, desc string) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: name, Method: http.MethodDelete, Path: path, Summary: summary, Description: desc,
			Params: reflect.TypeFor[MessageParams](), Response: row, Access: personOnly, Owners: owners,
		}
	}
	retract := func(name, path, summary, desc string) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: name, Method: http.MethodPost, Path: path, Summary: summary, Description: desc,
			Params: reflect.TypeFor[MessageParams](), Response: row, Access: accessAgent, Owners: owners,
			Codes: []httpserver.ErrorCode{grelotCode(wire.CodeRetractClosed), grelotCode(wire.CodeNotSender), grelotCode(wire.CodeClockUnsettled)},
		}
	}
	return []httpwire.Endpoint{
		del("posts.delete", "/posts/{id}", "Delete a message",
			"The owner deletes a message, leaving its tombstone; a repeat answers the tombstone."),
		del("announcements.delete", "/announcements/{id}", "Delete an announcement",
			"The owner deletes an announcement, leaving its tombstone; a repeat answers the tombstone."),
		{
			Name: "threads.delete", Method: http.MethodDelete, Path: "/threads/{id}", Summary: "Delete a thread",
			Description: "The owner deletes a thread with its messages; a task's thread is refused.",
			Params:      reflect.TypeFor[ThreadParams](), Access: personOnly, Owners: owners,
			Codes: []httpserver.ErrorCode{grelotCode(wire.CodeTaskThread)},
		},
		retract("posts.retract", "/posts/{id}/retract", "Retract a message",
			"The sender, or its delegate's parent, retracts a message within 1 hour of posting; a repeat answers the tombstone."),
		retract("announcements.retract", "/announcements/{id}/retract", "Retract an announcement",
			"The sender, or its delegate's parent, retracts an announcement within 1 hour of posting; a repeat answers the tombstone."),
	}
}

func (s *Server) removalBindings() []httpwire.Binding {
	return []httpwire.Binding{
		httpwire.Bind("posts.delete", s.remove(store.RemovalDeleted, false)),
		httpwire.Bind("announcements.delete", s.remove(store.RemovalDeleted, true)),
		httpwire.Bind("threads.delete", s.deleteThread),
		httpwire.Bind("posts.retract", s.remove(store.RemovalRetracted, false)),
		httpwire.Bind("announcements.retract", s.remove(store.RemovalRetracted, true)),
	}
}

// remove answers the handler that removes a post, or an announcement, as
// kind.
func (s *Server) remove(kind store.RemovalKind, announcement bool) func(context.Context, httpwire.Call[MessageParams, httpwire.None, httpwire.None, httpwire.None]) (MessageRow, error) {
	return func(ctx context.Context, c httpwire.Call[MessageParams, httpwire.None, httpwire.None, httpwire.None]) (MessageRow, error) {
		by := callerOf(ctx).ID
		m, first, err := s.stores.Messages.Remove(ctx, store.Remove{Kind: kind, ID: c.Params.ID, By: by, Announcement: announcement})
		if err != nil {
			return MessageRow{}, err
		}
		if first {
			s.metrics.Removals.Inc(string(kind))
			slog.InfoContext(ctx, "message removed", "kind", kind, "actor", by, "message", c.Params.ID, "announcement", announcement)
		}
		rows, err := s.messageRows(ctx, []store.Message{m})
		if err != nil {
			return MessageRow{}, err
		}
		return rows[0], nil
	}
}

func (s *Server) deleteThread(ctx context.Context, c httpwire.Call[ThreadParams, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
	by := callerOf(ctx).ID
	if err := s.stores.Messages.DeleteThread(ctx, c.Params.ID, by); err != nil {
		return httpwire.None{}, err
	}
	s.metrics.Removals.Inc(string(store.RemovalDeleted))
	slog.InfoContext(ctx, "thread removed", "kind", store.RemovalDeleted, "actor", by, "thread", c.Params.ID)
	return httpwire.None{}, nil
}
