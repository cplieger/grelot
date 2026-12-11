package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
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
	headerKey     = "Idempotency-Key"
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
	http      *http.Client
	keyed     *http.Client
	windows   map[string]time.Duration
	server    string
	token     string
	version   string
	configDir string
	Session   string
	As        string
	Self      bool
}

// NewAPI builds the API for cfg. clientVersion goes out as Grelot-Version; the
// server version an answer names is cached under configDir. A GET is retried
// with backoff on a network error or a retryable status other than 429,
// which answers at once naming its wait; a write is sent once, and a keyed
// write as Request.Keyed says. No redirect is followed, since one would
// carry the bearer and the key elsewhere. lookup supplies the proxy settings
// envx.Proxy reads, none meaning a direct dial; its refusal is returned as given.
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
	var tlsConf *tls.Config
	if cfg.Pin != "" {
		pin, err := ParsePin(cfg.Pin)
		if err != nil {
			return nil, err
		}
		u, err := url.Parse(cfg.Server)
		if err != nil {
			// Never quoted: the URL's user or query can hold a credential.
			return nil, errors.New("server is not a URL: set server: https://<host>[:<port>]")
		}
		tlsConf = pinnedTLS(pin, u.Hostname())
	}
	proxy, err := envx.Source{Lookup: lookup}.Proxy(httpclient.ProxyFunc)
	if err != nil {
		return nil, err
	}
	base, err := httpclient.CloneDefaultTransport(httpclient.WithProxy(proxy))
	if err != nil {
		return nil, err
	}
	if tlsConf != nil {
		base.TLSClientConfig = tlsConf.Clone()
	}
	c := httpclient.NewRetry(base, httpclient.RefuseAllRedirects, retry)
	c.Timeout = clientTimeout
	keyed, err := keyedClient(tlsConf, proxy)
	if err != nil {
		return nil, err
	}
	return &API{
		http: c, keyed: keyed, windows: keyedWindows(), server: cfg.Server, token: cfg.Token,
		version: clientVersion, configDir: configDir,
	}, nil
}

// keyedClient sends keyed writes. go/httpclient retries any request
// carrying an Idempotency-Key, and net/http replays one on its own when
// a reused connection fails, so each attempt takes a fresh HTTP/1.1
// connection and only doKeyed resends.
func keyedClient(tlsConf *tls.Config, proxy func(*http.Request) (*url.URL, error)) (*http.Client, error) {
	t, err := httpclient.CloneDefaultTransport(httpclient.WithProxy(proxy))
	if err != nil {
		return nil, err
	}
	if tlsConf != nil {
		t.TLSClientConfig = tlsConf.Clone()
	}
	t.DisableKeepAlives = true
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	return &http.Client{Transport: t, Timeout: clientTimeout, CheckRedirect: httpclient.RefuseAllRedirects}, nil
}

// keyedWindows is each keyed row's idempotency window by operation id,
// from the document this client was built with.
var keyedWindows = sync.OnceValue(func() map[string]time.Duration {
	var doc struct {
		Paths map[string]map[string]struct {
			Idempotency *struct {
				WindowS int64 `json:"window_s"`
			} `json:"x-idempotency"`
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	out := map[string]time.Duration{}
	if json.Unmarshal(docs.OpenAPI, &doc) != nil {
		return out
	}
	for _, ops := range doc.Paths {
		for _, op := range ops {
			if op.Idempotency != nil {
				out[op.OperationID] = time.Duration(op.Idempotency.WindowS) * time.Second
			}
		}
	}
	return out
})

// wireVersion is the Wire-Version of the document this client was built
// with: a server serving another answers a keyed write wire_mismatch.
var wireVersion = sync.OnceValue(func() string { return httpwire.WireVersion(docs.OpenAPI) })

// retryDelay is the first backoff of a retried call: a command waits on
// it, and a hook's budget bounds the whole call.
const retryDelay = 250 * time.Millisecond

// Request is one API call. Path is the route under the server URL, such as
// /api/v1/me; Header adds to the identity headers; Body, when not nil, goes out
// as JSON. Timeout bounds the call with its retries, defaultTimeout when
// zero. Keyed is set for a write to a keyed row, the only requests that
// carry an Idempotency-Key. Anonymous sends no bearer, no Grelot-Version
// and no identity header, for a public row: the client floor refuses only
// a request naming a version, so a client below it still reads the row.
type Request struct {
	Query     url.Values
	Header    http.Header
	Body      any
	Keyed     *Keyed
	Method    string
	Path      string
	Timeout   time.Duration
	Anonymous bool
}

// Keyed names a keyed write: Op is its row's operation id, Check the
// command that reads its result. One call carries one new key and its
// bytes on each send; it is resent once, and only when a send got no
// answer at all, inside the row's window. Any answer ends the call,
// reported as the result, a refusal or an *OutcomeError.
type Keyed struct {
	Op    string
	Check string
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

// APIError is a non-2xx answer. Msg is the server's reason, one line naming
// the fix; Code is its error code, such as conflict or the store's why.
// Upgrade is set when a server newer than this client refused a request it
// may have refused for that reason: the line naming the client to install.
// Wait is the delay the answer asks before a retry, also named in Msg; 0
// when it asks none. Remediation is the envelope's fix, Reason its reason
// and Fields its field errors, each sanitized to one line.
type APIError struct {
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
// repeats the refusal's.
func (e *APIError) Detail() []string {
	var out []string
	if e.Remediation != "" {
		out = append(out, "grelot: "+e.Remediation)
	}
	for _, f := range e.Fields {
		line := "grelot: field " + f.Path
		if f.Message != "" && f.Message != e.Msg {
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
// network failure or the call's timeout. Timeout tells the last apart in
// the message.
type UnreachableError struct {
	Err     error
	Server  string
	Timeout bool
}

func (e *UnreachableError) Error() string {
	if e.Timeout {
		return fmt.Sprintf("grelot: the server %s did not answer in time", e.Server)
	}
	return fmt.Sprintf("grelot: cannot reach the server %s: %v", e.Server, e.Err)
}

func (e *UnreachableError) Unwrap() error { return e.Err }

// OutcomeError is a keyed write that may have run: no send was answered,
// or the answer could not say. Running the command again sends a new
// key, so it could run twice; Check reads the result first, after Wait
// when the first send is still running.
type OutcomeError struct {
	Why   string
	Check string
	Wait  time.Duration
}

func (e *OutcomeError) Error() string {
	check := e.Check
	if e.Wait > 0 {
		check = fmt.Sprintf("%s in %s", check, e.Wait)
	}
	return fmt.Sprintf("grelot: %s, so the outcome is unknown: check %s before you try again", e.Why, check)
}

// Do sends r and decodes a 2xx JSON body into out when out is not nil. A
// non-2xx answer is an *APIError, a call that got no answer an
// *UnreachableError (for a keyed write, one never sent), a keyed write
// that may have run an *OutcomeError, and ctx's own end otherwise is ctx's
// error.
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
	if r.Keyed != nil {
		return a.doKeyed(ctx, callCtx, r, data, out)
	}
	req, err := a.request(callCtx, r, data, "")
	if err != nil {
		return Response{}, err
	}
	resp, err := a.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		timedOut := httpclient.CauseOf(err) == httpclient.CauseTimeout
		return Response{}, &UnreachableError{Server: a.server, Timeout: timedOut, Err: httpclient.LogSafeError(err)}
	}
	defer resp.Body.Close()
	body, err := httpclient.ReadLimitedBody(resp.Body, maxResponse)
	if err != nil {
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		return Response{}, &UnreachableError{Server: a.server, Timeout: callCtx.Err() != nil, Err: httpclient.LogSafeError(err)}
	}
	got, server := a.response(resp, body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		err := a.refusal(&got, resp, server)
		return got, err
	}
	return got, decode(r, body, out)
}

// doKeyed sends a keyed write as Keyed says. A send counts as sent once
// its headers were written: a send refused at connect reached no server.
func (a *API) doKeyed(ctx, callCtx context.Context, r *Request, data []byte, out any) (Response, error) {
	window, ok := a.windows[r.Keyed.Op]
	if !ok {
		return Response{}, fmt.Errorf("grelot: %s is no keyed row of this client's API", r.Keyed.Op)
	}
	key, first := newKey(), time.Now()
	var sent atomic.Bool
	trace := httptrace.WithClientTrace(callCtx, &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }})
	for resend := false; ; resend = true {
		req, err := a.request(trace, r, data, key)
		if err != nil {
			return Response{}, err
		}
		resp, err := a.keyed.Do(req)
		if err == nil {
			return a.keyedAnswer(ctx, r, resp, out)
		}
		if !resend && callCtx.Err() == nil && time.Since(first) < window {
			continue
		}
		return Response{}, a.unanswered(ctx, callCtx, r, sent.Load(), err)
	}
}

// unanswered is the error of a keyed write whose last send got no answer;
// sent is whether any send went out.
func (a *API) unanswered(ctx, callCtx context.Context, r *Request, sent bool, err error) error {
	switch {
	case ctx.Err() != nil && sent:
		return &OutcomeError{Why: whyStopped, Check: r.Keyed.Check}
	case ctx.Err() != nil:
		return ctx.Err()
	case !sent:
		return &UnreachableError{Server: a.server, Timeout: callCtx.Err() != nil, Err: httpclient.LogSafeError(err)}
	}
	why := "the server did not answer"
	if callCtx.Err() != nil {
		why += " in time"
	}
	return &OutcomeError{Why: why, Check: r.Keyed.Check}
}

// whyStopped is a keyed write whose command ended after a send went out.
const whyStopped = "the command was stopped before the server answered"

// The refusal codes only a keyed write answers.
const (
	codeInFlight          = "idempotency_in_flight"
	codeOutcomeUnknown    = "outcome_unknown"
	codeCredentialChanged = "idempotency_credential_changed" //nolint:gosec // G101: an error code, not a credential
	codeAnswerTooLarge    = "idempotency_answer_too_large"
)

// keyedAnswer reads the answer to a keyed write, reporting by what
// arrived: never resent, since the server answered it.
func (a *API) keyedAnswer(ctx context.Context, r *Request, resp *http.Response, out any) (Response, error) {
	defer resp.Body.Close()
	body, err := httpclient.ReadLimitedBody(resp.Body, maxResponse)
	if err != nil {
		why := "the server's answer was cut off"
		if ctx.Err() != nil {
			why = whyStopped
		}
		return Response{}, &OutcomeError{Why: why, Check: r.Keyed.Check}
	}
	got, server := a.response(resp, body)
	if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		return got, decode(r, body, out)
	}
	if err = keyedRefusal(r, &got, resp); err == nil {
		err = a.refusal(&got, resp, server)
	}
	return got, err
}

// keyedRefusal is the error of a refusal only a keyed write answers, nil
// for any other refusal.
func keyedRefusal(r *Request, got *Response, resp *http.Response) error {
	env, err := httpwire.DecodeEnvelope(got.Body)
	enveloped := err == nil
	switch {
	case enveloped && env.Code == codeInFlight:
		return &OutcomeError{Why: "the first send of this command is still running on the server", Check: r.Keyed.Check, Wait: retryAfter(resp, &env)}
	case enveloped && env.Code == codeOutcomeUnknown:
		return &OutcomeError{Why: "the server could not tell whether this command ran", Check: r.Keyed.Check}
	case enveloped && env.Code == codeCredentialChanged:
		return &OutcomeError{Why: "the credential changed between sends of this command", Check: r.Keyed.Check}
	case enveloped && env.Code == codeAnswerTooLarge:
		return &APIError{Status: got.Status, HTTP: got.Code, Code: codeAnswerTooLarge, Msg: "the server ran this command but no longer keeps its answer: read the result with " + r.Keyed.Check}
	case !enveloped && (got.Code == http.StatusBadGateway || got.Code == http.StatusGatewayTimeout):
		return &OutcomeError{Why: fmt.Sprintf("a gateway answered %d %s for the server", got.Code, http.StatusText(got.Code)), Check: r.Keyed.Check}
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
		return fmt.Errorf("grelot: the server's answer to %s %s is not the JSON this client reads; check that the client and server versions match with grelot version", r.Method, r.Path)
	}
	return nil
}

// bytes is r's body as the JSON every send of r carries, nil when r has
// none.
func (r *Request) bytes() ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	return json.Marshal(r.Body)
}

// request is one send of r with data; key, when set, goes out with the
// Wire-Version of this client's document.
func (a *API) request(ctx context.Context, r *Request, data []byte, key string) (*http.Request, error) {
	if !r.Anonymous && strings.HasPrefix(strings.ToLower(a.server), "http://") {
		return nil, &PlainHTTPError{Server: a.server}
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
		return nil, err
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
	if key != "" {
		req.Header.Set(headerKey, key)
		req.Header.Set(headerWire, wireVersion())
	}
	return req, nil
}

// newKey is a fresh Idempotency-Key: 16 random bytes as base64url, quoted
// as the RFC 8941 String the header carries.
func newKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error.
	return `"` + base64.RawURLEncoding.EncodeToString(b) + `"`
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
// from a server of version server; a redirect names its Location. A
// refusal below the floor names grelot update and no skew upgrade: the
// floor's line already names the client to install.
func (a *API) refusal(r *Response, resp *http.Response, server string) error {
	ae := &APIError{Status: r.Status, HTTP: r.Code, Msg: fmt.Sprintf("the server answered %d %s", r.Code, http.StatusText(r.Code))}
	env, err := httpwire.DecodeEnvelope(r.Body)
	location := resp.Header.Get("Location")
	if err == nil {
		ae.Msg, ae.Code, ae.Remediation, ae.Reason = a.oneLine(env.Message), a.oneLine(string(env.Code)), a.oneLine(env.Remediation), a.oneLine(env.Reason)
		for _, f := range env.Fields {
			ae.Fields = append(ae.Fields, Field{Path: a.oneLine(f.Path), Code: a.oneLine(f.Code), Message: a.oneLine(f.Message)})
		}
	} else if r.Code >= 300 && r.Code <= 399 && location != "" {
		ae.Msg += fmt.Sprintf(", a redirect to %s, which this client does not follow: set its server to the address that answers", a.oneLine(location))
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
