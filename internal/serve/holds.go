package serve

import (
	"context"
	"net/http"
	"sync"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/server"
)

// holds caps the requests httpwire's Held rows hold open, per credential
// and per server, and ends every one at a stop.
type holds struct {
	per      map[string]int
	cancels  map[uint64]context.CancelFunc
	next     uint64
	total    int
	perMax   int
	totalMax int
	mu       sync.Mutex
	stopped  bool
}

func newHolds(perMax, totalMax int) *holds {
	return &holds{perMax: perMax, totalMax: totalMax, per: map[string]int{}, cancels: map[uint64]context.CancelFunc{}}
}

type cancelKey struct{}

// stopping admits through server.Admitter and runs a held or streaming
// row under a context of its own. hold registers a Held row's, so a stop
// ends it; a stream's ends with its request.
type stopping struct {
	server.Admitter
}

func (g stopping) Admit(r *http.Request, a httpwire.Access, held bool) server.Decision {
	d := g.Admitter.Admit(r, a, held)
	if !held || d.Refusal != nil {
		return d
	}
	ctx := d.Ctx
	if ctx == nil {
		ctx = r.Context()
	}
	ctx, cancel := context.WithCancel(ctx)
	d.Ctx = context.WithValue(ctx, cancelKey{}, cancel)
	return d
}

// hold is httpwire's WithHold: a request past either cap answers
// held_limit and runs nothing; one admitted after stop runs with its
// context ended, so it answers at once.
func (h *holds) hold(r *http.Request) (release func(), refusal *httpwire.Error) {
	cancel, ok := r.Context().Value(cancelKey{}).(context.CancelFunc)
	if !ok {
		// Only a row stopping admitted can be stopped; httpwire logs this
		// answer and runs nothing.
		return nil, &httpwire.Error{Code: "internal_not_run", Message: "the held request has no context of its own"}
	}
	cred := httpwire.PrincipalOf(r.Context()).Credential()
	id, ok := h.take(cred, cancel)
	if !ok {
		cancel()
		return nil, &httpwire.Error{Code: "held_limit", Message: "too many requests are held open for this credential or this server"}
	}
	return func() {
		h.give(cred, id)
		cancel()
	}, nil
}

func (h *holds) take(cred string, cancel context.CancelFunc) (uint64, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.per[cred] >= h.perMax || h.total >= h.totalMax {
		return 0, false
	}
	h.next++
	h.per[cred]++
	h.total++
	h.cancels[h.next] = cancel
	if h.stopped {
		cancel()
	}
	return h.next, true
}

func (h *holds) give(cred string, id uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.per[cred]--
	if h.per[cred] == 0 {
		delete(h.per, cred)
	}
	h.total--
	delete(h.cancels, id)
}

// stop ends every held request's context, and every later one's.
func (h *holds) stop(context.Context) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopped = true
	for _, cancel := range h.cancels {
		cancel()
	}
}
