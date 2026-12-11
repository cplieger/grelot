package server

import (
	"context"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// sourceProduct is the product file's change-feed source. The accounts
// source's kinds are access's, registered with its rows.
const sourceProduct = "product"

// feedSources are the sources of GET /api/v1/events.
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
			Description: "Holds until the caller has an unread wake-eligible delivery, or for wait_ms; it wakes the caller at most once until its next inbox ack.",
			Request:     reflect.TypeFor[WaitBody](), Response: reflect.TypeFor[WaitAnswer](),
			Held: true, Personal: true, Access: accessAgentOrOwner, Codes: []errcode.Code{codeNotFound},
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
	who := callerOf(ctx).ID
	// The gate is read before the watch, so a wait already watching when
	// another wait answers the same wake answers it too.
	open, lifted := s.marks.open(who)
	// The watch is registered before the Unread read, so a wake committed
	// between the two is still received.
	wake, stop := s.stores.Wakes.Watch(who)
	defer stop()
	deadline := time.NewTimer(time.Duration(c.Body.WaitMS) * time.Millisecond)
	defer deadline.Stop()
	for {
		u, err := s.stores.Messages.Unread(ctx, who)
		if err != nil {
			return WaitAnswer{}, err
		}
		counts := unreadOf(u)
		if open && u.Wake > 0 {
			s.marks.set(who)
			return WaitAnswer{Wake: true, Counts: counts}, nil
		}
		select {
		case <-wake:
		case <-lifted:
			open, lifted = s.marks.open(who)
		case <-deadline.C:
			return WaitAnswer{Counts: counts}, nil
		case <-ctx.Done():
			return WaitAnswer{Counts: counts}, nil
		}
	}
}

// wakeMarks is the one-wake gate of events.wait, held in process memory
// only, so a restart forgets every mark and the first wait after it
// answers at once. An identity is marked from the wait that answered its
// wake to its next inbox ack; its channel is closed at that ack.
type wakeMarks struct {
	marked map[wire.IdentityID]chan struct{}
	mu     sync.Mutex
}

func newWakeMarks() *wakeMarks {
	return &wakeMarks{marked: map[wire.IdentityID]chan struct{}{}}
}

// open reports whether a wait may wake who now; when it may not, lifted is
// closed at who's next ack.
func (m *wakeMarks) open(who wire.IdentityID) (ok bool, lifted <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch, marked := m.marked[who]
	return !marked, ch
}

func (m *wakeMarks) set(who wire.IdentityID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, marked := m.marked[who]; !marked {
		m.marked[who] = make(chan struct{})
	}
}

func (m *wakeMarks) lift(who wire.IdentityID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ch, marked := m.marked[who]; marked {
		close(ch)
		delete(m.marked, who)
	}
}
