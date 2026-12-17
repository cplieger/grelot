// Package serve composes grelot's API from its table and the serving
// options, and serves it on httpserver's HTTPS and HTTP ports beside its
// operations listener.
package serve

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/obs"
	"github.com/cplieger/grelot/v2/internal/server"
)

// The settings the listeners come from, named in errors.
const (
	SettingAddr      = "LISTEN_ADDR"
	SettingPlainAddr = "PLAIN_LISTEN_ADDR"
	SettingOpsAddr   = "OPS_LISTEN_ADDR"
	SettingOpsHosts  = "ALLOWED_HOSTS"
	SettingDataDir   = "DATA_DIR"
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
	// opsErrs is the operations listener's own catalog, whose
	// host_not_allowed names ALLOWED_HOSTS; errs' sentence also answers a
	// host the product ports refuse, which ALLOWED_HOSTS does not admit.
	opsErrs httpserver.ErrorResponder
	holds   *holds
	names   httpserver.CredentialNames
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
	ops, err := httpwire.NewCatalog(httpwire.PlainSpecs(httpserver.HostRefusalSpecs(SettingOpsHosts)))
	if err != nil {
		return nil, err
	}
	t := api.Table()
	return &API{handler: api, errs: t.Catalog.Responder(), opsErrs: ops.Responder(), holds: h, names: credentialNames(t.Schemes)}, nil
}

// credentialNames are the gates' credentials besides Authorization: the
// cookie of every cookie scheme. No scheme kind takes a query parameter.
func credentialNames(schemes []httpwire.Scheme) httpserver.CredentialNames {
	var n httpserver.CredentialNames
	for _, s := range schemes {
		if s.Kind == httpwire.SchemeAPIKeyCookie {
			n.Cookies = append(n.Cookies, s.Param)
		}
	}
	return n
}

// Handler is the API as its listener serves it, without the access log.
func (a *API) Handler() http.Handler { return a.handler }

// Config is where Listen binds and what the operations listener serves.
type Config struct {
	Metrics *obs.Metrics
	Logger  *slog.Logger
	// DataDir is DATA_DIR, an absolute path; another is refused. The
	// listener keeps its private key files in tls/ and writes its public
	// trust bundle to tls-public/bundle.pem.
	DataDir string
	// Addr is LISTEN_ADDR's value (the HTTPS port), PlainAddr is
	// PLAIN_LISTEN_ADDR's (the HTTP port), and OpsAddr is
	// OPS_LISTEN_ADDR's, blank for no operations listener.
	Addr      string
	PlainAddr string
	OpsAddr   string
	// OpsHosts is ALLOWED_HOSTS: the hosts the operations listener
	// answers besides loopback, such as a scraper's. An entry no Host can
	// match is dropped and logged by position, and never stops Listen.
	OpsHosts []string
	// TrustedProxies, PublicURLs and Aliases are httpserver's settings
	// of those names. A refused entry is logged by position and never
	// stops Listen.
	TrustedProxies []string
	PublicURLs     []string
	Aliases        []string
}

// fromOne turns httpserver's zero-based refused positions into the
// one-based ones every refusal line of the log reports, as httpserver's
// own lines do (cplieger/go#879).
func fromOne(positions []int) []int {
	out := make([]int, len(positions))
	for i, p := range positions {
		out[i] = p + 1
	}
	return out
}

// fixedName is the DNS name every serving certificate carries, in the
// .internal domain reserved for private use, so no public DNS answers it.
const fixedName = "grelot.internal"

// hstsMaxAge is the shortest policy httpserver's gates take.
const hstsMaxAge = 365 * 24 * time.Hour

// Listeners are the bound HTTPS, HTTP and operations listeners. Serve
// them once.
type Listeners struct {
	https    net.Listener
	plain    net.Listener
	httpsSrv *http.Server
	plainSrv *http.Server
	ops      *httpserver.Ops
	holds    *holds
	cleanup  func(error) error
	draining atomic.Bool
}

// Listen opens the certificate store in c.DataDir and binds the HTTPS
// port, the HTTP port and the operations listener, each product port
// behind its httpserver gate. Two addresses that would share a socket
// are refused before anything is opened, and a later failure closes
// everything Listen opened.
func Listen(ctx context.Context, c *Config, a *API) (*Listeners, error) {
	https := httpserver.ListenSetting{Name: SettingAddr, Addr: c.Addr}
	plain := httpserver.ListenSetting{Name: SettingPlainAddr, Addr: c.PlainAddr}
	if err := httpserver.CheckListenAddrs(https, plain, httpserver.ListenSetting{Name: SettingOpsAddr, Addr: c.OpsAddr}); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(c.DataDir) {
		return nil, fmt.Errorf("serve: %s %q is not an absolute path", SettingDataDir, c.DataDir)
	}
	logger := cmp.Or(c.Logger, slog.Default())
	trusted, proxyRefused := httpserver.NewTrustedProxies(ctx, c.TrustedProxies, logger)
	authorities, hostsRefused := httpserver.NewAuthorities(c.PublicURLs, c.Aliases)
	if len(proxyRefused) > 0 {
		logger.Warn("trusted proxy entries refused", "positions", fromOne(proxyRefused))
	}
	if len(hostsRefused.PublicURLs)+len(hostsRefused.Aliases) > 0 {
		logger.Warn("host list entries refused", "public_urls", fromOne(hostsRefused.PublicURLs), "aliases", fromOne(hostsRefused.Aliases))
	}
	// The operations listener closes when its context ends, which is how
	// a failed start releases it.
	opsCtx, releaseOps := context.WithCancel(ctx)
	o := &opened{trusted: trusted, releaseOps: releaseOps}
	l, err := o.listen(ctx, opsCtx, c, a, authorities, logger)
	if err != nil {
		return nil, o.close(err)
	}
	// Serve's RunWithOps owns the listeners from here.
	o.bound = nil
	l.cleanup = o.close
	return l, nil
}

// opened is what Listen opened, for close to undo.
type opened struct {
	certs      *httpserver.Certs
	trusted    *httpserver.TrustedProxies
	releaseOps context.CancelFunc
	bound      []net.Listener
}

// close closes every listener still bound, the operations listener's
// context and both stores, joining their errors with cause.
func (o *opened) close(cause error) error {
	errs := []error{cause}
	for _, ln := range o.bound {
		errs = append(errs, ln.Close())
	}
	o.releaseOps()
	if o.certs != nil {
		errs = append(errs, o.certs.Close())
	}
	return errors.Join(append(errs, o.trusted.Close())...)
}

func (o *opened) listen(ctx, opsCtx context.Context, c *Config, a *API, authorities *httpserver.Authorities, logger *slog.Logger) (*Listeners, error) {
	var err error
	o.certs, err = httpserver.OpenCerts(ctx, httpserver.CertConfig{
		Dir: filepath.Join(c.DataDir, "tls"), TrustBundleFile: filepath.Join(c.DataDir, "tls-public", "bundle.pem"), FixedName: fixedName, Logger: logger,
	}, authorities)
	if err != nil {
		return nil, err
	}
	l := &Listeners{holds: a.holds}
	if l.https, err = httpserver.ListenTLS(ctx, httpserver.ListenSetting{Name: SettingAddr, Addr: c.Addr}, o.certs); err != nil {
		return nil, err
	}
	o.bound = append(o.bound, l.https)
	if l.plain, err = httpserver.Listen(ctx, httpserver.ListenSetting{Name: SettingPlainAddr, Addr: c.PlainAddr}); err != nil {
		return nil, err
	}
	o.bound = append(o.bound, l.plain)
	if l.ops, err = httpserver.ListenOps(opsCtx, httpserver.OpsConfig{
		Metrics: c.Metrics.Handler(), Healthz: http.HandlerFunc(l.healthz), Readyz: http.HandlerFunc(l.healthz), Errors: a.opsErrs,
		Logger: logger, Setting: SettingOpsAddr, Addr: c.OpsAddr, Hosts: c.OpsHosts, HostsSetting: SettingOpsHosts,
	}); err != nil {
		return nil, err
	}
	cfg := httpserver.GateConfig{
		Certs: o.certs, Trusted: o.trusted, CredentialNames: func() httpserver.CredentialNames { return a.names },
		HSTS: httpserver.HSTS{MaxAge: hstsMaxAge}, Errors: a.errs, Logger: logger,
	}
	httpsGate, err := httpserver.HTTPSGate(cfg)
	if err != nil {
		return nil, err
	}
	port, ok := l.https.Addr().(*net.TCPAddr)
	if !ok {
		return nil, fmt.Errorf("serve: the HTTPS listener's address %s is not TCP", l.https.Addr())
	}
	httpGate, err := httpserver.HTTPGate(cfg, port.Port)
	if err != nil {
		return nil, err
	}
	l.httpsSrv, l.plainSrv = gated(c, a, logger, httpsGate), gated(c, a, logger, httpGate)
	return l, nil
}

// gated is a's server behind gate, which runs below the access log and
// the recoverer and above every route.
func gated(c *Config, a *API, logger *slog.Logger, gate httpserver.Middleware) *http.Server {
	return httpserver.New(httpserver.Chain(a.handler,
		httpserver.Logging(httpserver.WithLogger(logger), httpserver.WithRecordRouteMetric(c.Metrics.RecordHTTP)),
		httpserver.Recoverer(httpserver.WithRecoverLogger(logger), httpserver.WithRecoverResponder(a.errs)),
		gate))
}

// Addr is the HTTPS listener's bound address.
func (l *Listeners) Addr() net.Addr { return l.https.Addr() }

// PlainAddr is the HTTP listener's bound address.
func (l *Listeners) PlainAddr() net.Addr { return l.plain.Addr() }

// OpsAddr is the operations listener's bound address, nil when it is off.
func (l *Listeners) OpsAddr() net.Addr { return l.ops.Addr() }

// Serve serves the three listeners until ctx ends or one fails, which
// stops the others, then closes what Listen opened. A stop answers every
// held request, then drains; /healthz and /readyz answer 503 from then on.
func (l *Listeners) Serve(ctx context.Context) error {
	opts := []httpserver.RunOption{httpserver.WithPreDrain(l.drain), httpserver.WithServeExit(l.drain)}
	return l.cleanup(httpserver.RunWithOps(ctx, l.ops,
		httpserver.Served{Server: l.httpsSrv, Listener: l.https, Options: opts},
		httpserver.Served{Server: l.plainSrv, Listener: l.plain, Options: opts}))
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
