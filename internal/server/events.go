package server

import (
	"context"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// sourceProduct is the product file's change-feed source. The accounts
// source's kinds are access's, registered with its rows.
const sourceProduct = "product"

// feedSources are the sources of GET /api/events.
var feedSources = []httpwire.FeedSource{{Name: sourceProduct, Log: true}}

// feedKinds are grelot's change kinds.
var feedKinds = []httpwire.FeedKind{
	{Name: "conversations", Source: sourceProduct},
	{Name: "tasks", Source: sourceProduct},
	{Name: "projects", Source: sourceProduct},
	{Name: "agents", Source: sourceProduct},
	{Name: "settings", Source: sourceProduct},
}

// ChangedEvent says which kinds changed at a revision; it carries no row
// and no id, so a reader re-reads each kind's view.
type ChangedEvent struct {
	Kinds    []string   `json:"kinds"`
	Revision wire.Count `json:"revision"`
}

// WaitBody is a held wait: the most it holds before answering with no
// wake.
type WaitBody struct {
	WaitMS wire.WaitMS `json:"wait_ms"`
}

// WaitAnswer says whether the wait woke the caller, with its unread counts;
// the caller then reads the page through inbox.list.
type WaitAnswer struct {
	Wake   bool         `json:"wake"`
	Counts UnreadCounts `json:"counts"`
}

func eventRows() []httpwire.Endpoint {
	return []httpwire.Endpoint{
		{
			Name: "events.stream", Method: http.MethodGet, Path: "/events", Summary: "Stream changes",
			Description: "Streams a changed event naming the kinds a commit changed, so the reader re-reads their views.",
			Kind:        httpwire.Stream, Feed: true, Access: accessAgentOrOwner, Owners: []*httpwire.Owner{store.FeedOwner},
			Events: []httpwire.Event{{Name: "changed", Data: reflect.TypeFor[ChangedEvent]()}},
		},
		{
			Name: "events.wait", Method: http.MethodPost, Path: "/events/wait", Summary: "Wait for a wake",
			Description: "Holds until the caller has an unread wake-eligible delivery, or for wait_ms. Once a wait answers a wake, a wait the same session starts later answers no wake before the caller's next inbox ack or a server restart, only its wait_ms; waits already holding when the wake lands each answer it.",
			Request:     reflect.TypeFor[WaitBody](), Response: reflect.TypeFor[WaitAnswer](),
			Held: true, Personal: true, Access: accessAgentOrOwner, Owners: []*httpwire.Owner{store.RowOwner}, Codes: []errcode.Code{codeNotFound},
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
		bind("events.wait", s.waitWake),
	}
}

func (s *Server) waitWake(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, WaitBody, httpwire.None]) (WaitAnswer, error) {
	bound := resolvedOf(httpwire.PrincipalOf(ctx)).bound
	who := bound.ID
	// The gate is read before the watch, so a wait already watching when
	// another wait answers the same wake answers it too.
	open, lifted := s.marks.open(who, bound)
	// The watch is registered before the Unread read, so a wake committed
	// between the two is still received.
	wake, stop := s.stores.Wakes.Watch(who)
	defer stop()
	deadline := time.NewTimer(time.Duration(c.Body.WaitMS) * time.Millisecond)
	defer deadline.Stop()
	for last := false; ; {
		u, err := s.stores.Messages.Unread(ctx, who)
		if err != nil {
			return WaitAnswer{}, err
		}
		counts := unreadOf(u)
		switch {
		case open && u.Wake > 0:
			s.marks.set(who, bound)
			return WaitAnswer{Wake: true, Counts: counts}, nil
		case last:
			return WaitAnswer{Counts: counts}, nil
		}
		select {
		case <-wake:
		case <-lifted:
			open, lifted = s.marks.open(who, bound)
		case <-deadline.C:
			// The deadline's counts are read again, under the binding the
			// call still holds, never kept from an earlier read.
			last = true
		case <-ctx.Done():
			return WaitAnswer{Counts: counts}, nil
		}
	}
}

// wakeMarks is events.wait's wake gate, in process memory only. A mark is
// keyed by the identity and the store.Bound its wait was admitted under,
// so a take-over or a transfer is not held back by a wake an earlier
// binding took. A mark holds back every later wait of its binding until
// the identity's next inbox ack, which drops all its marks, or a restart.
type wakeMarks struct {
	marked map[ids.Identity]map[store.Bound]chan struct{}
	mu     sync.Mutex
}

func newWakeMarks() *wakeMarks {
	return &wakeMarks{marked: map[ids.Identity]map[store.Bound]chan struct{}{}}
}

// open reports whether a wait of who under bound may wake now; when it
// may not, lifted is closed at who's next ack.
func (m *wakeMarks) open(who ids.Identity, bound store.Bound) (ok bool, lifted <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch, marked := m.marked[who][bound]
	return !marked, ch
}

func (m *wakeMarks) set(who ids.Identity, bound store.Bound) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, marked := m.marked[who][bound]; marked {
		return
	}
	if m.marked[who] == nil {
		m.marked[who] = map[store.Bound]chan struct{}{}
	}
	m.marked[who][bound] = make(chan struct{})
}

func (m *wakeMarks) lift(who ids.Identity) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ch := range m.marked[who] {
		close(ch)
	}
	delete(m.marked, who)
}
