// Package serve composes grelot's API from its table and the serving
// options, and serves it beside httpserver's operations listener.
package serve

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/obs"
	"github.com/cplieger/grelot/v2/internal/server"
)

// The settings the two listen addresses come from, named in errors.
const (
	SettingAddr    = "LISTEN_ADDR"
	SettingOpsAddr = "OPS_LISTEN_ADDR"
)

// The held-request caps a zero Limits field takes. One machine key carries
// every agent session on its machine, each holding a wait, so the
// per-credential cap is well above one host's agents.
const (
	DefaultHeldPerCredential = 64
	DefaultHeldTotal         = 1024
)

// Limits are the per-key rate and the held-request caps; a zero field
// takes its default (httpserver.KeyedRate's own for KeyRate).
type Limits struct {
	KeyRate           httpserver.KeyedRate
	HeldPerCredential int
	HeldTotal         int
}

// API is grelot's API with its serving options in place.
type API struct {
	handler http.Handler
	errs    httpserver.ErrorResponder
	holds   *holds
}

// NewAPI builds s's API admitted by g, refusing a client below floor,
// with l's key rate and held-request caps; origins is server.API's. A
// negative cap is an error.
func NewAPI(s *server.Server, g server.Admitter, origins func() []string, floor httpwire.ClientFloor, l Limits) (*API, error) {
	per, total := l.HeldPerCredential, l.HeldTotal
	if per < 0 || total < 0 {
		return nil, fmt.Errorf("serve: held-request caps %d per credential and %d in all; neither may be negative", per, total)
	}
	if per == 0 {
		per = DefaultHeldPerCredential
	}
	if total == 0 {
		total = DefaultHeldTotal
	}
	rate, err := httpserver.NewKeyedRateLimiter(l.KeyRate)
	if err != nil {
		return nil, err
	}
	h := newHolds(per, total)
	api, err := s.API(stopping{Admitter: g}, origins, httpwire.WithKeyRate(rate), httpwire.WithHold(h.hold), httpwire.WithClientFloor(floor))
	if err != nil {
		return nil, err
	}
	return &API{handler: api, errs: httpserver.ErrorResponder(api.Table().Catalog.Responder()), holds: h}, nil
}

// Handler is the API as its listener serves it, without the access log.
func (a *API) Handler() http.Handler { return a.handler }

// Config is where Listen binds and what the operations listener serves.
type Config struct {
	Metrics *obs.Metrics
	Logger  *slog.Logger
	// Addr is LISTEN_ADDR's value; OpsAddr is OPS_LISTEN_ADDR's, blank
	// for no operations listener.
	Addr    string
	OpsAddr string
}

// Listeners are the bound API and operations listeners. Serve them once.
type Listeners struct {
	api      net.Listener
	srv      *http.Server
	ops      *httpserver.Ops
	holds    *holds
	release  context.CancelFunc
	draining atomic.Bool
}

// Listen binds a's listener and the operations listener, refusing two
// settings that would share a socket before binding either.
func Listen(ctx context.Context, c *Config, a *API) (*Listeners, error) {
	if err := httpserver.CheckListenAddrs(
		httpserver.ListenSetting{Name: SettingAddr, Addr: c.Addr},
		httpserver.ListenSetting{Name: SettingOpsAddr, Addr: c.OpsAddr},
	); err != nil {
		return nil, err
	}
	l := &Listeners{holds: a.holds}
	// The operations listener closes when its context ends, so a failed
	// API bind releases it here.
	opsCtx, release := context.WithCancel(ctx)
	ops, err := httpserver.ListenOps(opsCtx, httpserver.OpsConfig{
		Metrics: c.Metrics.Handler(), Healthz: http.HandlerFunc(l.healthz), Readyz: http.HandlerFunc(l.healthz), Errors: a.errs,
		Logger: c.Logger, Setting: SettingOpsAddr, Addr: c.OpsAddr,
	})
	if err != nil {
		release()
		return nil, err
	}
	ln, err := httpserver.Listen(ctx, httpserver.ListenSetting{Name: SettingAddr, Addr: c.Addr})
	if err != nil {
		release()
		return nil, err
	}
	l.api, l.ops, l.release = ln, ops, release
	l.srv = httpserver.New(httpserver.Chain(a.handler,
		httpserver.Logging(httpserver.WithLogger(c.Logger), httpserver.WithRecordRouteMetric(c.Metrics.RecordHTTP)),
		httpserver.Recoverer(httpserver.WithRecoverLogger(c.Logger), httpserver.WithRecoverResponder(a.errs))))
	return l, nil
}

// Addr is the API listener's bound address.
func (l *Listeners) Addr() net.Addr { return l.api.Addr() }

// OpsAddr is the operations listener's bound address, nil when it is off.
func (l *Listeners) OpsAddr() net.Addr { return l.ops.Addr() }

// Serve serves both listeners until ctx ends or either fails, which stops
// the other. A stop answers every held request, then drains; /healthz and
// /readyz answer 503 from then on.
func (l *Listeners) Serve(ctx context.Context) error {
	defer l.release()
	return httpserver.RunWithOps(ctx, l.ops, httpserver.Served{
		Server: l.srv, Listener: l.api,
		Options: []httpserver.RunOption{httpserver.WithPreDrain(l.drain), httpserver.WithServeExit(l.drain)},
	})
}

func (l *Listeners) drain(ctx context.Context) {
	l.draining.Store(true)
	l.holds.stop(ctx)
}

func (l *Listeners) healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if l.draining.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("stopping\n"))
		return
	}
	_, _ = w.Write([]byte("ok\n"))
}
