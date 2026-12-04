package server

import (
	"context"
	"net/http"
	"reflect"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// The change feed's sources and the kinds each serves. The accounts
// source's kinds are access's, registered with its rows.
const (
	sourceProduct  = "product"
	sourceSettings = "settings"
)

// feedSources are the sources of GET /v1/events.
var feedSources = []httpwire.FeedSource{{Name: sourceProduct, Log: true}, {Name: sourceSettings, Log: true}}

// feedKinds are grelot's change kinds.
var feedKinds = []httpwire.FeedKind{
	{Name: "conversations", Source: sourceProduct},
	{Name: "tasks", Source: sourceProduct},
	{Name: "projects", Source: sourceProduct},
	{Name: "agents", Source: sourceProduct},
	{Name: "settings", Source: sourceSettings},
}

// ChangedEvent says which kinds changed at a revision; it carries no row
// and no id, so a reader re-reads each kind's view.
type ChangedEvent struct {
	Kinds    []string `json:"kinds"`
	Revision uint64   `json:"revision"`
}

// WaitBody is a held wait: the most it holds before answering unrung.
type WaitBody struct {
	WaitMS wire.WaitMS `json:"wait_ms"`
}

// WaitAnswer says whether the doorbell rang: a wake-eligible delivery is
// past the caller's last inbox read.
type WaitAnswer struct {
	Rung bool `json:"rung"`
}

func eventRows() []httpwire.Endpoint {
	return []httpwire.Endpoint{
		{
			Name: "events.stream", Method: http.MethodGet, Path: "/events", Summary: "Stream changes",
			Description: "Streams a changed event naming the kinds a commit changed, so the reader re-reads their views.",
			Kind:        httpwire.Stream, Access: accessAgentOrOwner,
			Events: []httpwire.Event{{Name: "changed", Data: reflect.TypeFor[ChangedEvent]()}},
		},
		{
			Name: "events.wait", Method: http.MethodPost, Path: "/events/wait", Summary: "Wait for a wake",
			Description: "Holds until the caller has a wake-eligible delivery past its last inbox read, or for wait_ms; one ring until the next inbox read.",
			Request:     reflect.TypeFor[WaitBody](), Response: reflect.TypeFor[WaitAnswer](),
			Held: true, Personal: true, Access: accessAgentOrOwner,
		},
	}
}

func (s *Server) eventBindings(c *httpwire.Catalog) []httpwire.Binding {
	stream := s.events
	if stream == nil {
		stream = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c.WriteError(w, r, &httpwire.Error{Code: codeUnavailable, Message: "the change feed is not served by this build"})
		})
	}
	return []httpwire.Binding{
		httpwire.BindStream("events.stream", stream),
		httpwire.Bind("events.wait", s.waitWake),
	}
}

func (s *Server) waitWake(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, WaitBody, httpwire.None]) (WaitAnswer, error) {
	rung, err := s.stores.Doorbell.Wait(ctx, callerOf(ctx).ID, time.Duration(c.Body.WaitMS)*time.Millisecond)
	return WaitAnswer{Rung: rung}, err
}
