package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cplieger/grelot/v2/internal/safetext"
	"github.com/cplieger/grelot/v2/internal/statefile"
	"github.com/cplieger/grelot/v2/internal/version"
)

// The headers the API reads and writes.
const (
	headerSession = "Grelot-Session"
	headerCalls   = "Api-Version"
	headerKey     = "Idempotency-Key"
)

// Calls is the version of the server's calls this client was written for.
const Calls = "2.0"

// defaultTimeout bounds a call, its retries included, when its Request sets
// none.
const defaultTimeout = 15 * time.Second

// maxResponse bounds a response body: an inbox page of 20 bodies of 64 KiB
// with their headers fits several times over.
const maxResponse = 8 << 20

// clientTimeout is the http.Client's ceiling, above every call's context
// deadline: the longest is a 55 s wait with its margin.
const clientTimeout = 2 * time.Minute

// API sends one command's requests to the server as one agent. Session is
// <provider>:<host session id>.
type API struct {
	http      *http.Client
	server    string
	token     string
	configDir string
	Session   string
}

// NewAPI builds the API for cfg. The version an answer names is cached under
// configDir. A GET, and a write
// carrying its Idempotency-Key (every one but a Request.Once), is retried
// with backoff on a network error or a retryable status other than 429,
// which answers at once naming its wait. No redirect is followed, since
// one would carry the bearer and the key elsewhere. lookup supplies the
// proxy variables proxyFunc reads, none meaning a direct dial; its refusal
// is returned as given.
func NewAPI(cfg *Config, lookup func(string) (string, bool), configDir string) (*API, error) {
	return newAPI(cfg, lookup, configDir, maxAttempts)
}

// NewOnceAPI is NewAPI sending every request once: a hook makes at most
// one request within its budget, and a version check reports a server
// that does not answer at once.
func NewOnceAPI(cfg *Config, lookup func(string) (string, bool), configDir string) (*API, error) {
	return newAPI(cfg, lookup, configDir, 1)
}

func newAPI(cfg *Config, lookup func(string) (string, bool), configDir string, attempts int) (*API, error) {
	base := newTransport(nil)
	if strings.HasPrefix(cfg.Server, "https://") {
		var err error
		if base, err = Transport(lookup); err != nil {
			return nil, err
		}
		if cfg.CA != "" {
			if base.TLSClientConfig.RootCAs, err = trusted(cfg.CA); err != nil {
				return nil, err
			}
		}
	} else {
		// Unencrypted, a proxy would read the key, and the server takes none
		// that comes through one.
		tuneTransport(base)
	}
	c := &http.Client{
		Transport:     &retryTransport{next: base, retry: retryAnswer, attempts: attempts, delay: retryDelay},
		CheckRedirect: refuseRedirects,
		Timeout:       clientTimeout,
	}
	return &API{http: c, server: cfg.Server, token: cfg.Token, configDir: configDir}, nil
}

// maxCA bounds the file of certificates.
const maxCA = 256 << 10

// trusted is the system's certificates and those in file.
func trusted(file string) (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	data, err := statefile.Read(file, maxCA)
	switch {
	case err != nil:
		return nil, fmt.Errorf("the file ca: names in the client config cannot be read: %w", err)
	case !pool.AppendCertsFromPEM(data):
		return nil, fmt.Errorf("the file ca: names in the client config, %s, holds no certificate: take the server's data/tls-public/bundle.pem", file)
	}
	return pool, nil
}

// Transport is the transport of every call the client sends, with the
// proxy the variables lookup supplies, as NewAPI says; grelot update's
// calls, which carry no token, use it too.
func Transport(lookup func(string) (string, bool)) (*http.Transport, error) {
	proxy, err := proxyFunc(lookup)
	if err != nil {
		return nil, err
	}
	t := newTransport(proxy)
	tuneTransport(t)
	return t, nil
}

// tuneTransport changes the transport Transport builds; it does nothing
// outside tests, which point it at a test server.
var tuneTransport = func(*http.Transport) {}

// retryDelay is the first backoff of a retried call: a command waits on
// it, and a hook's budget bounds the whole call.
const retryDelay = 250 * time.Millisecond

// Request is one API call. Path is the route under the server URL, such as
// /api/agent; Header adds to the identity headers; Body, when not nil, goes out
// as JSON. Timeout bounds the call with its retries, defaultTimeout when
// zero. A write other than a GET carries a new Idempotency-Key, which every
// retry of the call re-sends, unless Once is set: the route takes no key
// and the call is sent once.
type Request struct {
	Query   url.Values
	Header  http.Header
	Body    any
	Method  string
	Path    string
	Timeout time.Duration
	Once    bool
}

// Response is an answer: the status line made of what it says of the agent
// that asked, and its raw body. Do returns it beside an *APIError too.
type Response struct {
	Status string
	Body   []byte
	Code   int
}

// APIError is a non-2xx answer. Msg is the server's reason, one line naming
// the fix; Code is its error code.
type APIError struct {
	Msg  string
	Code string
	HTTP int
}

func (e *APIError) Error() string { return "grelot: " + e.Msg }

// UnreachableError is a call the server never answered: no connection, a
// network failure or the call's timeout. Timeout tells the last apart, so a
// post can say its outcome is unknown instead of reading it as a refusal.
// Its text names the server's configured URL, which holds no user, query or
// fragment, and the failure's class, never the error's own text, which can
// carry a proxy's login or an address.
type UnreachableError struct {
	Server  string
	failure failure
	Timeout bool
}

func (e *UnreachableError) Error() string {
	if e.Timeout {
		return fmt.Sprintf("grelot: the server %s did not answer in time", e.Server)
	}
	return fmt.Sprintf("grelot: cannot reach the server %s: %s", e.Server, e.failure)
}

// Do sends r and decodes a 2xx JSON body into out when out is not nil. A
// non-2xx answer is an *APIError, a call never answered an
// *UnreachableError, and ctx's own end is ctx's error.
func (a *API) Do(ctx context.Context, r *Request, out any) (Response, error) {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := a.request(callCtx, r)
	if err != nil {
		return Response{}, err
	}
	resp, err := a.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		return Response{}, a.unreachable(callCtx, err)
	}
	defer resp.Body.Close()
	body, err := readLimited(resp.Body, maxResponse)
	if err != nil {
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		return Response{}, a.unreachable(callCtx, err)
	}
	got := Response{Body: body, Code: resp.StatusCode}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		err := a.refusal(&got)
		return got, err
	}
	var said struct {
		You    *You   `json:"you"`
		Server string `json:"server"`
	}
	if json.Unmarshal(body, &said) == nil && said.You != nil {
		got.Status = said.You.line(time.Now())
		a.noteVersion(said.Server)
	}
	if out != nil && json.Unmarshal(body, out) != nil {
		return got, fmt.Errorf("grelot: the server's answer to %s %s is not the JSON this client reads; check that the client and server versions match with grelot version", r.Method, r.Path)
	}
	return got, nil
}

func (a *API) unreachable(callCtx context.Context, err error) *UnreachableError {
	f := failureOf(callCtx, err)
	return &UnreachableError{Server: a.server, Timeout: f == failTimeout || f == failDeadline, failure: f}
}

func (a *API) request(ctx context.Context, r *Request) (*http.Request, error) {
	u := a.server + r.Path
	if len(r.Query) > 0 {
		u += "?" + r.Query.Encode()
	}
	body := io.Reader(http.NoBody)
	if r.Body != nil {
		data, err := json.Marshal(r.Body)
		if err != nil {
			return nil, err
		}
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
	if r.Body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set(headerCalls, Calls)
	if a.Session != "" {
		req.Header.Set(headerSession, a.Session)
	}
	if r.Method != http.MethodGet && !r.Once {
		req.Header.Set(headerKey, newKey())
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

// errorBody is the server's error answer.
type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Fields  []struct {
		Path string `json:"path"`
		Code string `json:"code"`
		Min  *int   `json:"min"`
		Max  *int   `json:"max"`
	} `json:"fields"`
}

// text is the refusal in one line, with every faulty part.
func (e *errorBody) text() string {
	parts := make([]string, 1, 1+len(e.Fields))
	parts[0] = e.Message
	for _, f := range e.Fields {
		p := f.Path + " " + strings.ReplaceAll(f.Code, "_", " ")
		if f.Min != nil && f.Max != nil {
			p += fmt.Sprintf(" (%d to %d)", *f.Min, *f.Max)
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, "; ")
}

// oneLine is s on one line with the bearer redacted, raw or percent-encoded:
// a server or proxy can reflect the Authorization it was sent.
func (a *API) oneLine(s string) string {
	return safetext.Redact(s, a.token, url.QueryEscape(a.token), url.PathEscape(a.token))
}

// noteVersion caches the server version an answer names.
func (a *API) noteVersion(v string) {
	f := LoadFacts(a.configDir)
	if _, ok := version.Parse(v); !ok || v == f.Version {
		return
	}
	f.Version = v
	saveFacts(a.configDir, f)
}

// refusal reads a non-2xx answer.
func (a *API) refusal(r *Response) error {
	var eb errorBody
	if json.Unmarshal(r.Body, &eb) != nil || eb.Message == "" {
		eb = errorBody{Message: fmt.Sprintf("the server answered %d %s", r.Code, http.StatusText(r.Code))}
	}
	msg := eb.text()
	if eb.Code == KeyRefused { // the server's words are for people too, who can sign in
		msg = "the server does not take this machine's key: it is wrong, or was taken away"
	}
	return &APIError{HTTP: r.Code, Msg: a.oneLine(msg), Code: a.oneLine(eb.Code)}
}

// Me reads the agent that asks; turn and signal are a prompt hook's.
func (a *API) Me(ctx context.Context, q url.Values) (*Myself, Response, error) {
	var me Myself
	resp, err := a.Do(ctx, &Request{Method: http.MethodGet, Path: "/api/agent", Query: q}, &me)
	if err != nil {
		return nil, resp, err
	}
	return &me, resp, nil
}
