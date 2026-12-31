package client

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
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
	// clientTimeout is above every call's own: the longest document, on the slowest line.
	clientTimeout = 2 * time.Hour
	// slowest is how many bytes a second a line carries at the least. A call gets the time
	// for its size on top.
	slowest = 2 << 10
	// maxResponse holds the longest document, however it is written in JSON, with what lies in it.
	maxResponse = 32 << 20
	// retryDelay is the first pause before a repeat, and retryMost the longest. A command
	// waits for it.
	retryDelay = 250 * time.Millisecond
	retryMost  = 2 * time.Second
	// leastTry is how much time has to be left for one more try. One with less would only hide what
	// the last one has said.
	leastTry = time.Second
)

// patience is how many times as long the program waits for an answer. Only the tests that start it as a program of its own build it with
// another one: with the race detector on a busy machine an answer takes longer than anybody would wait.
var patience = "1"

func patiently(d time.Duration) time.Duration {
	n, _ := strconv.Atoi(patience)
	return time.Duration(max(n, 1)) * d
}

// API makes the calls of one command.
type API struct {
	http   *http.Client
	server string
	token  string
	// Session and As say who calls on this machine. Session is <tool>:<its session>.
	Session string
	As      string
	// Theirs is what the server has said last of itself: the version of its API, and its build.
	Theirs string
	// Paths is where all repositories lie, as the server has said last.
	Paths string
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
	keepAtHome(base, cfg.Server)
	return &API{
		http:   &http.Client{Transport: base, CheckRedirect: refuseRedirects, Timeout: clientTimeout},
		server: cfg.Server, token: cfg.Key,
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
	// IfMatch is the state that a change was made from, by its tag.
	IfMatch string
	// Timeout bounds the call with its repeats, 15 seconds when it is 0. The time that its
	// body takes on a slow line comes on top.
	Timeout time.Duration
	// Repeats says that a second time changes nothing more.
	Repeats bool
	// Makes says that a second time would make it twice. It is sent with a key by which the
	// server knows it again.
	Makes bool
	// Passive says that the program asks by itself, and nobody looks at what comes.
	Passive bool
}

// known reports whether the server knows a repeat of the call, and does it once: by its key, or
// by the state that a change was made from.
func (c *Call) known() bool { return c.Makes || c.Method == http.MethodPut }

// RefusedError is an answer of the server that says no.
type RefusedError struct {
	Code       string  `json:"code"`
	Message    string  `json:"message"`
	Reason     string  `json:"reason"`
	Fields     []Field `json:"fields"`
	Facts      wire.Facts
	RetryAfter time.Duration `json:"-"`
	Body       []byte        `json:"-"` // as it came, without the key
	Status     int           `json:"-"` // of HTTP
	Wire       string        `json:"-"` // the version of the API that the server has
	Sent       bool          `json:"-"` // an earlier try, or this one, can have been done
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

func (r *RefusedError) Error() string { return "the server refused the call: " + r.Code }

// UnreachableError is a call the server never answered. Its text names the server's address
// as the config has it and the class of the failure, never the error's own text, which can
// carry a proxy's login or an address.
type UnreachableError struct {
	Server  string
	failure failure
	// status is what something in front of the server has answered in its place, 0 for nothing,
	// and wait how long it wants to be left alone.
	status int
	wait   time.Duration
	// Sent says that the server may have it all the same.
	Sent bool
}

// Sent reports whether the server can have done what a call asked for that ended with err.
func Sent(err error) bool {
	gone, silent := errors.AsType[*UnreachableError](err)
	no, refused := errors.AsType[*RefusedError](err)
	return silent && gone.Sent || refused && no.Sent
}

func (e *UnreachableError) Error() string {
	switch {
	case e.status >= 500:
		return fmt.Sprintf("the server %s cannot be reached: something in front of it answered %d", e.Server, e.status)
	case e.status != 0:
		return fmt.Sprintf("what answers at %s is no grelot server (%d): look at server in config.json", e.Server, e.status)
	case e.failure == failTimeout || e.failure == failDeadline:
		return fmt.Sprintf("the server %s did not answer in time", e.Server)
	}
	return fmt.Sprintf("the server %s cannot be reached: %s", e.Server, e.failure)
}

// Do makes a call and reads its answer into out, where that is not nil. It returns the
// answer as it came. A refusal is a *RefusedError, a call without an answer an
// *UnreachableError, and the end of ctx its own error.
func (a *API) Do(ctx context.Context, c *Call, out any) ([]byte, error) {
	t := &tries{Call: c, pause: retryDelay, lasts: patiently(cmp.Or(c.Timeout, defaultTimeout))}
	if c.Body != nil {
		t.body = []byte(plainJSON(c.Body))
	}
	all := 1
	if c.Makes {
		t.key = `"` + rand.Text() + `"`
	}
	if c.known() { // there is time for the repeat
		t.lasts, all = t.lasts/2, 2
	}
	t.lasts += time.Duration(len(t.body)) * time.Second / slowest
	until := time.Now().Add(time.Duration(all) * t.lasts)
	for {
		body, err := a.try(ctx, t, min(t.lasts, time.Until(until)), out)
		if err != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if wait, again := t.again(err); again && !a.Once && wait+leastTry < time.Until(until) && sleep(ctx, wait) == nil {
			continue
		}
		if gone, ok := errors.AsType[*UnreachableError](err); ok {
			gone.Sent = t.sent
		}
		if no, ok := errors.AsType[*RefusedError](err); ok {
			no.Sent = t.sent
		}
		return body, err
	}
}

// tries is one call with its repeats.
type tries struct {
	*Call
	body  []byte
	key   string        // by which the server knows a repeat
	lasts time.Duration // each of them, at most
	count int
	pause time.Duration
	sent  bool // the server may have done it
}

// again reports whether a call is made once more after an error, and when.
func (t *tries) again(err error) (wait time.Duration, again bool) {
	t.count++
	wait, t.pause = jitter(t.pause), min(2*t.pause, retryMost)
	if gone, ok := errors.AsType[*UnreachableError](err); ok {
		t.sent = t.sent || gone.Sent
		again = gone.failure.transient() || t.known() && gone.failure == failDeadline
		return max(gone.wait, wait), again && t.goesOn(!gone.Sent)
	}
	no, ok := errors.AsType[*RefusedError](err)
	if !ok {
		return 0, false
	}
	t.sent = t.sent || no.Sent || mayHaveRun[no.Code]
	if no.Code == codeInFlight {
		return retryMost / 2, true
	}
	again = retryStatus(no.Status) || t.sent && no.Status == http.StatusTooManyRequests
	return max(no.RetryAfter, wait), again && t.goesOn(nothingRan[no.Code])
}

// goesOn reports whether a call may be made once more. One that the server knows again and may
// have been done goes on until its time is over: a repeat is safe, and only the answer to it says
// what became of the first.
func (t *tries) goesOn(nothingDone bool) bool {
	safe := nothingDone || t.Repeats || t.Method == http.MethodGet
	return t.known() && t.sent || safe && t.count < maxAttempts
}

const codeInFlight = "idempotency_in_flight"

// mayHaveRun are the refusals that leave open what became of the call.
var mayHaveRun = map[string]bool{codeInFlight: true, "internal_error": true, "outcome_unknown": true}

// nothingRan are the refusals of a server that will do it in a moment.
var nothingRan = map[string]bool{"store_unavailable": true, "accounts_unavailable": true, "internal_not_run": true}

// flow is an answer that has more time as long as something of it comes.
type flow struct {
	io.Reader
	over *time.Timer
}

func (f *flow) Read(p []byte) (int, error) {
	n, err := f.Reader.Read(p)
	if n > 0 {
		f.over.Reset(patiently(defaultTimeout))
	}
	return n, err
}

func (a *API) try(ctx context.Context, c *tries, lasts time.Duration, out any) ([]byte, error) {
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	over := time.AfterFunc(lasts, func() { end(context.DeadlineExceeded) })
	defer over.Stop()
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
	body, err := readLimited(&flow{resp.Body, over}, maxResponse)
	if err != nil {
		return nil, gone(err)
	}
	v := resp.Header.Get(headerWire)
	if v != "" {
		a.Theirs = v + " " + resp.Header.Get(wire.HeaderBuild)
		a.Paths = cmp.Or(resp.Header.Get(wire.HeaderPaths), a.Paths)
	}
	other := &UnreachableError{Server: a.server, Sent: true, failure: failProxy, status: resp.StatusCode, wait: retryAfter(resp.Header.Get("Retry-After"))}
	switch refused := resp.StatusCode < 200 || resp.StatusCode > 299; {
	case v == "":
		return nil, other
	case refused:
		if no := a.refusal(resp, body); no.Code != "" {
			no.Wire = v
			return body, no
		}
		return nil, other
	case !Fits(v):
		return body, &RefusedError{Code: "wire_mismatch", Status: resp.StatusCode, Wire: v, Sent: true}
	case out != nil && json.Unmarshal(body, out) != nil:
		return nil, other
	}
	return body, nil
}

// headerWire is in every answer of a grelot server, and in none of what stands in front of it.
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

func (a *API) request(ctx context.Context, c *tries) (*http.Request, error) {
	u := a.server + c.Path
	if len(c.Query) > 0 {
		u += "?" + c.Query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, c.Method, u, bytes.NewReader(c.body))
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
	set(wire.HeaderSession, a.Session)
	set(wire.HeaderAs, a.As)
	set("Idempotency-Key", c.key)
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
func (a *API) refusal(resp *http.Response, body []byte) *RefusedError {
	r := &RefusedError{}
	var said struct {
		*RefusedError
		Detail       json.RawMessage `json:"detail"`
		RetryAfterMS int64           `json:"retry_after_ms"`
	}
	said.RefusedError = r
	if json.Unmarshal(body, &said) != nil {
		r.Code = ""
	}
	if json.Unmarshal(said.Detail, &r.Facts) != nil {
		r.Facts = wire.Facts{}
	}
	r.Status = resp.StatusCode
	r.RetryAfter = max(time.Duration(said.RetryAfterMS)*time.Millisecond, retryAfter(resp.Header.Get("Retry-After")))
	r.Message = a.withoutKey(r.Message)
	r.Body = a.clean(body)
	return r
}

func (a *API) withoutKey(s string) string {
	inJSON := strings.TrimSuffix(strings.TrimPrefix(plainJSON(a.token), `"`), `"`)
	return safetext.Redact(s, a.token, url.QueryEscape(a.token), url.PathEscape(a.token), inJSON)
}

// clean is a JSON object without the key. It is written anew, so that the key has one form.
func (a *API) clean(object []byte) []byte {
	var all map[string]any
	in := json.NewDecoder(bytes.NewReader(object))
	in.UseNumber()
	if in.Decode(&all) != nil {
		return nil
	}
	return []byte(a.withoutKey(plainJSON(all)))
}

// plainJSON is a value that JSON has a form for, with no letter escaped that need not be.
func plainJSON(v any) string {
	var b strings.Builder
	out := json.NewEncoder(&b)
	out.SetEscapeHTML(false)
	_ = out.Encode(v)
	return strings.TrimSpace(b.String())
}
