package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cplieger/grelot/internal/safetext"
	"github.com/cplieger/grelot/internal/wire"
)

const (
	// defaultTimeout bounds a call with its repeats when it sets none.
	defaultTimeout = 15 * time.Second
	// clientTimeout is above every call's own: the longest wait is 55 seconds.
	clientTimeout = 2 * time.Minute
	// maxResponse holds a page of the inbox with a text of 64 KiB, however it is written in
	// JSON, several times over.
	maxResponse = 8 << 20
	// retryDelay is the first pause before a repeat. A command waits for it.
	retryDelay = 250 * time.Millisecond
)

// API makes the calls of one command.
type API struct {
	http   *http.Client
	server string
	token  string
	// Machine, Session and As say who calls. Session is <tool>:<its session>.
	Machine string
	Session string
	As      string
	// Once makes each call a single time: a hook has no time for more.
	Once bool
}

// NewAPI is the API of the server that the config names. lookup supplies the proxy
// variables proxyFunc reads; its refusal is returned as given.
func NewAPI(cfg *Config, lookup func(string) (string, bool)) (*API, error) {
	base, err := Transport(lookup)
	if err != nil {
		return nil, err
	}
	return &API{
		http:   &http.Client{Transport: base, CheckRedirect: refuseRedirects, Timeout: clientTimeout},
		server: cfg.Server, token: cfg.Token, Machine: cfg.Machine,
	}, nil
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

// Call is one call of the API. It is repeated when nothing of it has arrived, and a read or
// one that Repeats also when nobody answered it.
type Call struct {
	Query  url.Values
	Body   any // sent as JSON, unless it is nil
	Method string
	Path   string // below the server's address, as /api/me
	// IfMatch is the revision that a change was made from.
	IfMatch string
	// Timeout bounds the call with its repeats, 15 seconds when it is 0.
	Timeout time.Duration
	// Repeats says that a second time changes nothing more.
	Repeats bool
	// Passive says that the program asks by itself, and nobody looks at what comes.
	Passive bool
}

// Refusal is an answer of the server that says no.
type Refusal struct {
	// Code is empty when something else than grelot has answered, such as a proxy.
	Code       string  `json:"code"`
	Message    string  `json:"message"`
	Reason     string  `json:"reason"`
	Fields     []Field `json:"fields"`
	Facts      wire.Facts
	RetryAfter time.Duration `json:"-"`
	Body       []byte        `json:"-"` // as it came
	Status     int           `json:"-"` // of HTTP
}

// Field is a part of the call that is wrong.
type Field struct {
	Range *struct {
		Max *int64 `json:"max"`
		Of  string `json:"of"`
	} `json:"range"`
	Path string `json:"path"`
	Code string `json:"code"`
}

func (r *Refusal) Error() string { return "the server refused the call: " + r.Code }

// UnreachableError is a call the server never answered. Its text names the server's address
// as the config has it and the class of the failure, never the error's own text, which can
// carry a proxy's login or an address.
type UnreachableError struct {
	Server  string
	failure failure
	// Sent says that the server may have it all the same.
	Sent bool
}

func (e *UnreachableError) Error() string {
	if e.failure == failTimeout || e.failure == failDeadline {
		return fmt.Sprintf("the server %s did not answer in time", e.Server)
	}
	return fmt.Sprintf("the server %s cannot be reached: %s", e.Server, e.failure)
}

// Do makes a call and reads its answer into out, where that is not nil. It returns the
// answer as it came. A refusal is a *Refusal, a call without an answer an
// *UnreachableError, and the end of ctx its own error.
func (a *API) Do(ctx context.Context, c *Call, out any) ([]byte, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	pause := retryDelay
	for n := 1; ; n++ {
		body, err := a.try(callCtx, c)
		if err != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if wait, again := c.again(err, pause); again && !a.Once && n < maxAttempts && sleep(callCtx, wait) == nil {
			pause *= 2
			continue
		}
		if err == nil && out != nil && json.Unmarshal(body, out) != nil {
			err = errors.New("the server's answer is not what this program reads: grelot version shows whether the two fit together")
		}
		return body, err
	}
}

// again reports whether a call is made once more after an error, and when.
func (c *Call) again(err error, pause time.Duration) (wait time.Duration, again bool) {
	repeats := c.Repeats || c.Method == http.MethodGet
	if gone, ok := errors.AsType[*UnreachableError](err); ok {
		return jitter(pause), gone.failure.transient() && (repeats || !gone.Sent)
	}
	if no, ok := errors.AsType[*Refusal](err); ok {
		return max(no.RetryAfter, jitter(pause)), retryStatus(no.Status) && (repeats || nothingRan[no.Code])
	}
	return 0, false
}

// nothingRan are the refusals of a server that will do it in a moment.
var nothingRan = map[string]bool{"store_unavailable": true, "accounts_unavailable": true, "internal_not_run": true}

func (a *API) try(ctx context.Context, c *Call) ([]byte, error) {
	var sent atomic.Bool
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { sent.Store(true) }}
	req, err := a.request(httptrace.WithClientTrace(ctx, trace), c)
	if err != nil {
		return nil, err
	}
	gone := func(err error) error {
		return &UnreachableError{Server: a.server, Sent: sent.Load(), failure: failureOf(ctx, err)}
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, gone(err)
	}
	defer resp.Body.Close()
	body, err := readLimited(resp.Body, maxResponse)
	if err != nil {
		return nil, gone(err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return body, a.refusal(resp, body)
	}
	if v := resp.Header.Get(headerWire); v != "" && !Fits(v) {
		return body, &Refusal{Code: "wire_mismatch", Status: resp.StatusCode, Body: body}
	}
	return body, nil
}

const headerWire = "Wire-Version"

// Fits reports whether a program built for [wire.Version] can rely on a server of version v:
// the first number is the same, and the second is no lower.
func Fits(v string) bool {
	number := func(s string) (major, minor int) {
		a, b, _ := strings.Cut(s, ".")
		major, _ = strconv.Atoi(a)
		minor, _ = strconv.Atoi(b)
		return major, minor
	}
	theirs, theirsToo := number(v)
	ours, oursToo := number(wire.Version)
	return theirs == ours && theirsToo >= oursToo
}

func (a *API) request(ctx context.Context, c *Call) (*http.Request, error) {
	u := a.server + c.Path
	if len(c.Query) > 0 {
		u += "?" + c.Query.Encode()
	}
	var body io.Reader = http.NoBody
	if c.Body != nil {
		data, err := json.Marshal(c.Body)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, c.Method, u, body)
	if err != nil {
		return nil, err
	}
	set := func(name, value string) {
		if value != "" {
			req.Header.Set(name, value)
		}
	}
	set("Authorization", "Bearer "+a.token)
	set(headerWire, wire.Version)
	set(wire.HeaderMachine, a.Machine)
	set(wire.HeaderSession, a.Session)
	set(wire.HeaderAs, a.As)
	if c.Body != nil {
		set("Content-Type", "application/json")
	}
	if c.IfMatch != "" {
		set("If-Match", `"`+c.IfMatch+`"`)
	}
	if c.Passive {
		set("Wire-Passive", "?1")
	}
	return req, nil
}

// refusal reads an answer that says no. What it says is taken without the key, which a proxy
// can send back.
func (a *API) refusal(resp *http.Response, body []byte) *Refusal {
	r := &Refusal{}
	var said struct {
		*Refusal
		Detail       json.RawMessage `json:"detail"`
		RetryAfterMS int64           `json:"retry_after_ms"`
	}
	said.Refusal = r
	if json.Unmarshal(body, &said) != nil {
		r.Code = ""
	}
	if json.Unmarshal(said.Detail, &r.Facts) != nil {
		r.Facts = wire.Facts{}
	}
	r.Status, r.Body = resp.StatusCode, body
	r.RetryAfter = max(time.Duration(said.RetryAfterMS)*time.Millisecond, retryAfter(resp.Header.Get("Retry-After")))
	r.Message = safetext.Redact(r.Message, a.token, url.QueryEscape(a.token), url.PathEscape(a.token))
	return r
}
