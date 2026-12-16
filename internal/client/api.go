package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/envx/v3"
	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/textsafe"
	"github.com/cplieger/grelot/v2/docs"
	"github.com/cplieger/grelot/v2/internal/version"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// The headers the API reads and writes.
const (
	headerVersion = wire.HeaderVersion
	headerSession = wire.HeaderSession
	headerAs      = wire.HeaderAs
	headerSelf    = wire.HeaderSelf
	headerStatus  = "Grelot-Status"
	headerWire    = "Wire-Version"
)

// defaultTimeout bounds a call, its retries included, when its Request sets
// none.
const defaultTimeout = 15 * time.Second

// maxResponse bounds a response body: an inbox page of 20 bodies of 64 KiB
// with their headers fits several times over.
const maxResponse = 8 << 20

// clientTimeout is the http.Client's ceiling, above every call's context
// deadline: the longest is a 55 s wait with its margin.
const clientTimeout = 2 * time.Minute

// API sends one command's requests to the server as one caller. Session is
// <provider>:<host session id>, empty for a command that acts as no one;
// As and Self are the delegate headers, Grelot-As and Grelot-Self.
type API struct {
	http   *http.Client
	server string
	// host is the server URL's host, which its certificate must name, and
	// addr its host and port, the most of the URL an error or a line names:
	// the URL's path can carry a gateway credential.
	host, addr string
	token      string
	version    string
	configDir  string
	Session    string
	As         string
	Self       bool
	// pin is whether a pin: chose the roots the certificate is checked
	// against.
	pin bool
}

// NewAPI builds the API for cfg. clientVersion goes out as Grelot-Version; the
// server version an answer names is cached under configDir. A GET is retried
// with backoff on a network error or a retryable status other than 429,
// which answers at once naming its wait; a write is sent once, and one
// with Request.Check as it says. No redirect is followed, since one would
// carry the bearer elsewhere. lookup supplies the proxy settings
// envx.Proxy reads, none meaning a direct dial; its refusal is returned as given.
// A cfg.Pin replaces the system's roots, and is refused where it cannot
// hold: see pinned.
func NewAPI(cfg *Config, clientVersion, configDir string, lookup func(string) (string, bool)) (*API, error) {
	return newAPI(cfg, clientVersion, configDir, lookup, httpclient.TransportConfig{BaseDelay: retryDelay, CheckRetry: checkRetry})
}

// checkRetry is the library's verdict less 429: a rate-limited call's wait
// is up to a minute, past a call's budget.
func checkRetry(_ context.Context, resp *http.Response, err error) (bool, error) {
	if err != nil {
		return httpclient.IsTransient(err), nil
	}
	return resp.StatusCode != http.StatusTooManyRequests && httpclient.IsRetryableStatus(resp.StatusCode), nil
}

// NewOnceAPI is NewAPI sending a GET once too: a hook makes at most one
// request within its budget, and a version check reports a server that
// does not answer at once.
func NewOnceAPI(cfg *Config, clientVersion, configDir string, lookup func(string) (string, bool)) (*API, error) {
	return newAPI(cfg, clientVersion, configDir, lookup, httpclient.TransportConfig{MaxAttempts: -1})
}

func newAPI(cfg *Config, clientVersion, configDir string, lookup func(string) (string, bool), retry httpclient.TransportConfig) (*API, error) {
	proxy, err := envx.Source{Lookup: lookup}.Proxy(httpclient.ProxyFunc)
	if err != nil {
		return nil, err
	}
	var tlsConf *tls.Config
	if cfg.Pin != "" {
		if tlsConf, proxy, err = pinned(cfg.Server, cfg.Pin, proxy); err != nil {
			return nil, err
		}
	}
	base := newTransport(httpclient.WithProxy(proxy))
	if tlsConf != nil {
		base.TLSClientConfig = tlsConf
	}
	c := httpclient.NewRetry(base, httpclient.RefuseAllRedirects, retry)
	c.Timeout = clientTimeout
	a := &API{http: c, server: cfg.Server, pin: cfg.Pin != "", token: cfg.Token, version: clientVersion, configDir: configDir}
	if u, err := url.Parse(cfg.Server); err == nil {
		a.host, a.addr = u.Hostname(), u.Host
	}
	return a, nil
}

// Addr is the server URL's host and port, the most of the URL a line may
// name.
func (a *API) Addr() string { return a.addr }

// newTransport builds NewAPI's base transport; a test replaces it to
// reach the dialer.
var newTransport = httpclient.Transport

// certReason is certReason for this client's server, or "" when the
// handshake that failed was an https:// proxy's own, not the server's.
func (a *API) certReason(err error) string {
	if pce, ok := httpclient.ProxyConnectErrorOf(err); ok && pce.ProxyConnectReason() == httpclient.ProxyTLSFailed {
		return ""
	}
	return certReason(err, a.host, a.pin)
}

// wireVersion is the Wire-Version of the document this client was built
// with: a server serving another answers a write that names it
// wire_mismatch, before anything runs.
var wireVersion = sync.OnceValue(func() string { return httpwire.WireVersion(docs.OpenAPI) })

// retryDelay is the first backoff of a retried call: a command waits on
// it, and a hook's budget bounds the whole call.
const retryDelay = 250 * time.Millisecond

// Request is one API call. Path is the route under the server URL, such as
// /api/me; Header adds to the identity headers; Body, when not nil, goes out
// as JSON. Timeout bounds the call with its retries, defaultTimeout when
// zero. Anonymous sends no bearer, no Grelot-Version and no identity
// header, for a public row: the client floor refuses only a request naming
// a version, so a client below it still reads the row.
type Request struct {
	Query  url.Values
	Header http.Header
	Body   any
	Method string
	Path   string
	// Check is the command that reads a write's result, set on the writes
	// that take an Idempotency-Key once the server serves keyed rows. Such a
	// write goes out with this client's Wire-Version, since httpwire refuses
	// a keyed write naming none; another write names none, so a server
	// release never refuses it as wire_mismatch. One with Check that may
	// have reached the server without a definite answer is an *OutcomeError
	// naming Check.
	Check     string
	Timeout   time.Duration
	Anonymous bool
}

// Response is an answer: its status line and the server version it names,
// each sanitized to one line, and its raw body. Do returns it beside an
// *APIError too.
type Response struct {
	Status  string
	Version string
	Body    []byte
	Code    int
}

// APIError is a non-2xx answer. Msg is the server's one-line reason naming
// the fix, Code its error code, such as conflict or the store's why.
// Upgrade, set when a newer server refused the request, perhaps for being
// newer, names the client to install. Wait is the retry delay the answer
// asks, also named in Msg, 0 for none. Remediation, Reason and Fields are
// the envelope's, each sanitized to one line. DetailJSON is the code's
// typed detail as sent, unchecked: a reader decodes it into the type the
// code declares and sanitizes what it prints.
type APIError struct {
	DetailJSON  json.RawMessage
	Status      string
	Msg         string
	Code        string
	Upgrade     string
	Remediation string
	Reason      string
	Fields      []Field
	HTTP        int
	Wait        time.Duration
}

// Field is one field a refusal names: its path in the request, its code
// and what is wrong with it.
type Field struct {
	Path    string
	Code    string
	Message string
}

func (e *APIError) Error() string { return "grelot: " + e.Msg }

// Detail is the lines printed under the refusal's message: the
// remediation, then one line per field, its message left out where it
// repeats the refusal's message or remediation.
func (e *APIError) Detail() []string {
	var out []string
	if e.Remediation != "" {
		out = append(out, "grelot: "+e.Remediation)
	}
	for _, f := range e.Fields {
		line := "grelot: field " + f.Path
		if f.Message != "" && f.Message != e.Msg && f.Message != e.Remediation {
			line += ": " + f.Message
		}
		if f.Code != "" {
			line += " (" + f.Code + ")"
		}
		out = append(out, line)
	}
	return out
}

// UnreachableError is a call the server never answered: no connection, a
// network failure, a certificate check that failed or the call's timeout.
// Timeout and Cert, the reason class of a failed certificate check, tell
// the last two apart in the message. Addr is the server's host and port,
// never its URL, whose path can carry a gateway credential.
type UnreachableError struct {
	Err     error
	Addr    string
	Cert    string
	Timeout bool
}

func (e *UnreachableError) Error() string {
	if e.Cert != "" {
		return fmt.Sprintf("grelot: the server %s failed its certificate check: %s", e.Addr, e.Cert)
	}
	if e.Timeout {
		return fmt.Sprintf("grelot: the server %s did not answer in time", e.Addr)
	}
	return fmt.Sprintf("grelot: cannot reach the server %s: %v", e.Addr, e.Err)
}

func (e *UnreachableError) Unwrap() error { return e.Err }

// OutcomeError is a write with Request.Check that may have run: it was
// sent and no answer said whether it ran. Running the command again could
// run it twice, so Check reads the result first.
type OutcomeError struct {
	Why   string
	Check string
}

func (e *OutcomeError) Error() string {
	return fmt.Sprintf("grelot: %s, so the outcome is unknown: check %s before you try again", e.Why, e.Check)
}

// Do sends r and decodes a 2xx JSON body into out when out is not nil. A
// non-2xx answer is an *APIError, a call that got no answer an
// *UnreachableError (for a write with Check, one never sent), a write with
// Check that may have run an *OutcomeError, and ctx's own end otherwise is
// ctx's error.
func (a *API) Do(ctx context.Context, r *Request, out any) (Response, error) {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	data, err := r.bytes()
	if err != nil {
		return Response{}, err
	}
	// A send counts as sent once its headers were written: a send refused
	// at connect reached no server.
	var sent atomic.Bool
	sendCtx := httptrace.WithClientTrace(callCtx, &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }})
	req, err := a.request(sendCtx, r, data)
	if err != nil {
		return Response{}, err
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return Response{}, a.unanswered(ctx, callCtx, r, sent.Load(), err)
	}
	defer resp.Body.Close()
	body, err := httpclient.ReadLimitedBody(resp.Body, maxResponse)
	switch {
	case err != nil && r.Check != "":
		why := "the server's answer was cut off"
		if ctx.Err() != nil {
			why = whyStopped
		}
		return Response{}, &OutcomeError{Why: why, Check: r.Check}
	case err != nil && ctx.Err() != nil:
		return Response{}, ctx.Err()
	case err != nil:
		return Response{}, &UnreachableError{Addr: a.addr, Timeout: callCtx.Err() != nil, Err: httpclient.LogSafeError(err)}
	}
	got, server := a.response(resp, body)
	if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		return got, decode(r, body, out)
	}
	if err = unknownOutcome(r, &got); err == nil {
		err = a.refusal(&got, resp, server)
	}
	return got, err
}

// unanswered is the error of a call that got no answer; sent is whether
// its send went out.
func (a *API) unanswered(ctx, callCtx context.Context, r *Request, sent bool, err error) error {
	switch {
	case r.Check != "" && sent && ctx.Err() != nil:
		return &OutcomeError{Why: whyStopped, Check: r.Check}
	case ctx.Err() != nil:
		return ctx.Err()
	case r.Check == "" || !sent:
		timedOut := callCtx.Err() != nil || httpclient.CauseOf(err) == httpclient.CauseTimeout
		return &UnreachableError{Addr: a.addr, Cert: a.certReason(err), Timeout: timedOut, Err: httpclient.LogSafeError(err)}
	}
	why := "the server did not answer"
	if callCtx.Err() != nil {
		why += " in time"
	}
	return &OutcomeError{Why: why, Check: r.Check}
}

// whyStopped is a write whose command ended after its send went out.
const whyStopped = "the command was stopped before the server answered"

// codeOutcomeUnknown is the server's refusal of a write it cannot say ran,
// and codeInternal its failure of one that may have run: httpwire answers
// internal_not_run for a failure before the handler ran.
const (
	codeOutcomeUnknown = "outcome_unknown"
	codeInternal       = "internal_error"
)

// unknownOutcome is the error of a write with Check whose refusal cannot
// say whether it ran, nil for any other answer.
func unknownOutcome(r *Request, got *Response) error {
	if r.Check == "" {
		return nil
	}
	env, err := httpwire.DecodeEnvelope(got.Body)
	switch enveloped := err == nil; {
	case enveloped && env.Code == codeOutcomeUnknown:
		return &OutcomeError{Why: "the server could not tell whether this command ran", Check: r.Check}
	case enveloped && env.Code == codeInternal:
		return &OutcomeError{Why: "the server failed after it may have run this command", Check: r.Check}
	case !enveloped && got.Code == http.StatusInternalServerError:
		return &OutcomeError{Why: fmt.Sprintf("the server answered %d %s", got.Code, http.StatusText(got.Code)), Check: r.Check}
	case !enveloped && (got.Code == http.StatusBadGateway || got.Code == http.StatusGatewayTimeout):
		return &OutcomeError{Why: fmt.Sprintf("a gateway answered %d %s for the server", got.Code, http.StatusText(got.Code)), Check: r.Check}
	}
	return nil
}

// retryAfter is an answer's Retry-After in whole seconds, else env's
// retry_after_ms, 0 when it names neither.
func retryAfter(resp *http.Response, env *httpwire.Envelope) time.Duration {
	if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	if env.RetryAfterMS > 0 {
		return time.Duration(env.RetryAfterMS) * time.Millisecond
	}
	return 0
}

// response is resp's Response with body, and the server version it names
// or the cached one.
func (a *API) response(resp *http.Response, body []byte) (got Response, server string) {
	got = Response{
		Status:  a.oneLine(resp.Header.Get(headerStatus)),
		Version: a.oneLine(resp.Header.Get(headerVersion)),
		Body:    body, Code: resp.StatusCode,
	}
	return got, a.noteVersion(resp.Header.Get(headerVersion))
}

// decode reads a 2xx body into out when out is not nil.
func decode(r *Request, body []byte, out any) error {
	if out != nil && json.Unmarshal(body, out) != nil {
		return &NotJSONError{Route: r.Method + " " + r.Path}
	}
	return nil
}

// NotJSONError is a 2xx answer to Route that is not the JSON this client
// reads, such as a proxy's sign-in page or a server of another version.
type NotJSONError struct{ Route string }

func (e *NotJSONError) Error() string {
	return "grelot: the server's answer to " + e.Route + " is not the JSON this client reads; check that the client and server versions match with grelot version"
}

// bytes is r's body as the JSON every send of r carries, nil when r has
// none.
func (r *Request) bytes() ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	return json.Marshal(r.Body)
}

// request is r's send with data; one with Check goes out with the
// Wire-Version of this client's document.
func (a *API) request(ctx context.Context, r *Request, data []byte) (*http.Request, error) {
	if !r.Anonymous && strings.HasPrefix(strings.ToLower(a.server), "http://") {
		return nil, ErrPlainHTTP
	}
	u := a.server + r.Path
	if len(r.Query) > 0 {
		u += "?" + r.Query.Encode()
	}
	body := io.Reader(http.NoBody)
	if data != nil {
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, u, body)
	if err != nil {
		// A *url.Error quotes the URL; LogSafeError keeps only its cause.
		return nil, httpclient.LogSafeError(err)
	}
	for name, values := range r.Header {
		for _, v := range values {
			req.Header.Add(name, v)
		}
	}
	if data != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.Anonymous {
		return req, nil
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set(headerVersion, a.version)
	if a.Session != "" {
		req.Header.Set(headerSession, a.Session)
	}
	if a.As != "" {
		req.Header.Set(headerAs, a.As)
	}
	if a.Self {
		req.Header.Set(headerSelf, wire.SelfOn)
	}
	if r.Check != "" {
		req.Header.Set(headerWire, wireVersion())
	}
	return req, nil
}

// redirectOrigin is the scheme and host a Location names, "" for one that
// names none, such as a relative or opaque one. Nothing else of it is ever
// shown: its user, path, query or fragment can carry a credential.
func redirectOrigin(location string) string {
	u, err := url.Parse(location)
	if err != nil || u.Scheme == "" || u.Hostname() == "" || u.Opaque != "" {
		return ""
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
}

// oneLine is s on one line with the bearer redacted, raw or percent-encoded:
// a server or proxy can reflect the Authorization it was sent.
func (a *API) oneLine(s string) string {
	t, _ := textsafe.RedactSingleLineCapped(s, math.MaxInt, "", a.token, url.QueryEscape(a.token), url.PathEscape(a.token))
	return t
}

// noteVersion caches the server version an answer names and answers it,
// or the cached one when the answer names none.
func (a *API) noteVersion(v string) string {
	f := LoadFacts(a.configDir)
	if _, ok := version.Parse(v); !ok || v == f.Version {
		return f.Version
	}
	f.Version = v
	saveFacts(a.configDir, f)
	return v
}

// skewStatus are the refusals a newer server may answer a request it no
// longer reads: a malformed request, a route or method it dropped, a body
// it no longer takes.
var skewStatus = map[int]bool{
	http.StatusBadRequest: true, http.StatusNotFound: true, http.StatusMethodNotAllowed: true,
	http.StatusUnsupportedMediaType: true, http.StatusUnprocessableEntity: true,
}

// CodeUpgradeRequired is the refusal of a client below the server's floor.
const CodeUpgradeRequired = "upgrade_required"

// lineFloor leads the floor's refusal, whose message is the server's
// install line: a client too old to have grelot update installs from it.
const lineFloor = "this client is too old for this server: run grelot update, or "

// refusal reads a non-2xx answer r, httpwire's error envelope, in resp
// from a server of version server. A redirect with no envelope names at most
// its Location's scheme and host. A refusal below the floor names grelot
// update and no skew upgrade: the floor's line already names the client to
// install.
func (a *API) refusal(r *Response, resp *http.Response, server string) error {
	ae := &APIError{Status: r.Status, HTTP: r.Code, Msg: fmt.Sprintf("the server answered %d %s", r.Code, http.StatusText(r.Code))}
	env, err := httpwire.DecodeEnvelope(r.Body)
	location := resp.Header.Get("Location")
	if err == nil {
		ae.Msg, ae.Code, ae.Remediation, ae.Reason = a.oneLine(env.Message), a.oneLine(string(env.Code)), a.oneLine(env.Remediation), a.oneLine(env.Reason)
		ae.DetailJSON = env.Detail
		for _, f := range env.Fields {
			ae.Fields = append(ae.Fields, Field{Path: a.oneLine(f.Path), Code: a.oneLine(string(f.Code)), Message: a.oneLine(f.Message)})
		}
	} else if r.Code >= 300 && r.Code <= 399 && location != "" {
		target := ""
		if origin := redirectOrigin(location); origin != "" {
			target = " to " + a.oneLine(origin)
		}
		ae.Msg += fmt.Sprintf(", a redirect%s, which this client does not follow: set its server to the address that answers", target)
	}
	if ae.Wait = retryAfter(resp, &env); ae.Wait > 0 {
		ae.Msg += fmt.Sprintf("; try again in %s", ae.Wait)
	}
	if ae.Code == CodeUpgradeRequired {
		ae.Msg = lineFloor + ae.Msg
		return ae
	}
	if skewStatus[r.Code] && older(a.version, server) {
		ae.Upgrade = upgradeLine(a.version, server)
	}
	return ae
}
