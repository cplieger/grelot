package serve

import (
	"context"
	"net/http"
	"sync"

	"github.com/cplieger/go/httpwire"
)

// holds caps the requests httpwire holds open, its Held rows and Keyed join
// waiters, per credential and per server, and ends every one at a stop.
type holds struct {
	credential func(*http.Request) string
	catalog    *httpwire.Catalog
	per        map[string]int
	cancels    map[uint64]context.CancelFunc
	next       uint64
	total      int
	perMax     int
	totalMax   int
	mu         sync.Mutex
	stopped    bool
}

func newHolds(credential func(*http.Request) string, catalog *httpwire.Catalog, perMax, totalMax int) *holds {
	return &holds{
		credential: credential, catalog: catalog, perMax: perMax, totalMax: totalMax,
		per: map[string]int{}, cancels: map[uint64]context.CancelFunc{},
	}
}

// wrap is httpwire's WithHold: a request past either cap answers held_limit
// and runs nothing; one admitted after stop runs with its context ended, so
// it answers at once.
func (h *holds) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		cred := h.credential(r)
		id, ok := h.take(cred, cancel)
		if !ok {
			h.catalog.WriteError(w, r, &httpwire.Error{Code: "held_limit", Message: "too many requests are held open for this credential or this server"})
			return
		}
		defer h.give(cred, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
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
