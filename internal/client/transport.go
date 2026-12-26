package client

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The retry rules of go/httpclient as the client used them: at most three
// attempts, an equal-jitter backoff from retryDelay that doubles, a
// Retry-After honoured up to retryAfterCap, and a discarded answer drained
// up to drainLimit before its connection is reused.
const (
	maxAttempts   = 3
	retryAfterCap = 60 * time.Second
	drainLimit    = 64 << 10
)

// newTransport is net/http's documented DefaultTransport, read afresh so no
// other package's change to that global reaches it, with proxy as its
// proxy. It sets no response-header timeout: the held waits answer after
// up to 55 s, and each call's context bounds them.
func newTransport(proxy func(*http.Request) (*url.URL, error)) *http.Transport {
	return &http.Transport{
		Proxy:                 proxy,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
			if resp.StatusCode != http.StatusOK {
				return &proxyAnswerError{status: resp.StatusCode}
			}
			return nil
		},
	}
}

// proxyAnswerError is a proxy's refusal of a CONNECT, by its status only.
type proxyAnswerError struct{ status int }

func (e *proxyAnswerError) Error() string {
	return "the proxy answered " + strconv.Itoa(e.status) + " to CONNECT"
}

// refuseRedirects answers a 3xx as it is: no redirect is followed, since
// one would carry the bearer and the key to another place.
func refuseRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// retryTransport sends a request again, up to attempts times in all, when
// its answer or error is one retry accepts. Only a GET, HEAD, OPTIONS or
// TRACE, or a request carrying its Idempotency-Key, is sent more than
// once, and only when its body can be read again.
type retryTransport struct {
	next     http.RoundTripper
	retry    func(context.Context, *http.Response, error) bool
	attempts int
	delay    time.Duration
}

func (rt *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !rt.canRetry(req) {
		return rt.next.RoundTrip(req)
	}
	ctx := req.Context()
	backoff := rt.delay
	for n := 0; ; n++ {
		try, err := attempt(req, n)
		if err != nil {
			return nil, err
		}
		resp, err := rt.next.RoundTrip(try)
		if n == rt.attempts-1 || !rt.retry(ctx, resp, err) {
			return resp, err
		}
		wait := waitBefore(resp, backoff)
		drain(resp)
		if err := sleep(ctx, wait); err != nil {
			return nil, err
		}
		backoff *= 2
	}
}

// attempt is the request for attempt n, the first one as given and every
// later one with its body read again.
func attempt(req *http.Request, n int) (*http.Request, error) {
	try := req.Clone(req.Context())
	if n > 0 && req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		try.Body = body
	}
	return try, nil
}

// waitBefore is the wait before the next attempt: the answer's Retry-After
// when it gives one, else the jittered backoff.
func waitBefore(resp *http.Response, backoff time.Duration) time.Duration {
	if resp != nil {
		if hint := retryAfter(resp.Header.Get("Retry-After")); hint > 0 {
			return hint
		}
	}
	return jitter(backoff)
}

// sleep waits d, or answers ctx's error when it ends first, so a wait never
// runs past the call's deadline.
func sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (rt *retryTransport) canRetry(req *http.Request) bool {
	switch req.Method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
	default:
		if req.Header.Get(headerKey) == "" {
			return false
		}
	}
	return rt.attempts > 1 && (req.Body == nil || req.Body == http.NoBody || req.GetBody != nil)
}

// jitter is a wait in [d/2, d], "equal jitter": a floor under the backoff
// and no herd of clients retrying together.
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	half := d / 2
	return half + rand.N(half+1) //nolint:gosec // jitter, not a secret
}

// retryAfter reads a Retry-After of delta seconds or an HTTP date, capped
// at retryAfterCap; anything else, or a time already past, is 0.
func retryAfter(h string) time.Duration {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0
	}
	if strings.Trim(h, "0123456789") == "" {
		if h = strings.TrimLeft(h, "0"); h == "" {
			return 0
		}
		if len(h) > 6 {
			return retryAfterCap
		}
		n, _ := strconv.Atoi(h)
		return min(time.Duration(n)*time.Second, retryAfterCap)
	}
	if len(h) > 64 {
		return 0
	}
	if t, err := http.ParseTime(h); err == nil {
		if d := time.Until(t); d > 0 {
			return min(d, retryAfterCap)
		}
	}
	return 0
}

// drain reads up to drainLimit of a discarded answer and closes it, so its
// connection can serve the next attempt.
func drain(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, drainLimit))
	_ = resp.Body.Close()
}

// retryStatus reports whether a server's answer is worth asking again:
// 408, or a 5xx other than those whose answer repeats (501, 505, 506, 508,
// 510, 511). A 429 is not: a rate-limited post waits up to a minute, past a
// call's budget, and its refusal names the wait.
func retryStatus(code int) bool {
	switch code {
	case http.StatusRequestTimeout:
		return true
	case http.StatusNotImplemented, http.StatusHTTPVersionNotSupported, http.StatusVariantAlsoNegotiates,
		http.StatusLoopDetected, http.StatusNotExtended, http.StatusNetworkAuthenticationRequired:
		return false
	}
	return code >= 500 && code <= 599
}

// retryAnswer is the client's retry rule for a request under ctx: a
// transient failure, or an answer retryStatus accepts.
func retryAnswer(ctx context.Context, resp *http.Response, err error) bool {
	if err != nil {
		return failureOf(ctx, err).transient()
	}
	return resp != nil && retryStatus(resp.StatusCode)
}

// failure is the class of an error no server answered: what the client
// says about it, never the error's own text, which can carry a URL, a
// proxy's login or an address.
type failure int

const (
	failOther failure = iota
	failRefused
	failReset
	failClosed
	failTimeout
	failDeadline
	failTLS
	failUntrusted
	failProxyCert
	failDNS
	failNoHost
	failProxy
	failProxyRefused
	failCanceled
	failTooLarge
)

const ownAuthority = ". If it comes from an authority of your own, add that authority to the system's trusted certificates"

var failureText = [...]string{
	failOther:        "a network error",
	failRefused:      "connection refused",
	failReset:        "connection reset",
	failClosed:       "the connection closed before an answer",
	failTimeout:      "timed out",
	failDeadline:     "timed out",
	failTLS:          "TLS handshake failed",
	failUntrusted:    "this machine does not trust its certificate" + ownAuthority,
	failProxyCert:    "this machine does not trust the certificate of the HTTPS proxy" + ownAuthority,
	failDNS:          "the host name did not resolve in time",
	failNoHost:       "no such host",
	failProxy:        "the proxy could not be reached",
	failProxyRefused: "the proxy refused the connection",
	failCanceled:     "cancelled",
	failTooLarge:     "the answer is over the client's limit",
}

func (f failure) String() string { return failureText[f] }

// transient reports whether the class is worth a retry: a refused, reset
// or closed connection, a dial or handshake timeout, a DNS answer that did
// not come, or a proxy that could not be reached. A context's end, the
// call's deadline included, a certificate, a host that does not exist and
// a body over the cap are answers a retry repeats.
func (f failure) transient() bool {
	switch f {
	case failRefused, failReset, failClosed, failTimeout, failDNS, failProxy:
		return true
	}
	return false
}

// Failure is what the client says of err, the error of a request under ctx
// that no answer ended: its class, never its text.
func Failure(ctx context.Context, err error) string { return failureOf(ctx, err).String() }

// errTooLarge is a body over its cap.
var errTooLarge = errors.New("grelot: the answer is over the client's limit")

// failureOf classifies err, the error of a round trip under ctx, by type
// and errno only. Only ctx's own end is the call's deadline or a cancel: a
// net.Dialer's timeout matches context.DeadlineExceeded too.
func failureOf(ctx context.Context, err error) failure { //nolint:gocyclo // one flat switch over the error classes, in the order they must be tried
	var (
		dnsErr      *net.DNSError
		opErr       *net.OpError
		netErr      net.Error
		certErr     *tls.CertificateVerificationError
		unknown     x509.UnknownAuthorityError
		invalid     x509.CertificateInvalidError
		host        x509.HostnameError
		recErr      tls.RecordHeaderError
		alert       tls.AlertError
		proxyAnswer *proxyAnswerError
	)
	ended := ctx.Err()
	switch {
	case errors.Is(err, errTooLarge):
		return failTooLarge
	case errors.Is(ended, context.Canceled):
		return failCanceled
	case ended != nil:
		return failDeadline
	case errors.As(err, &unknown) && errors.As(err, &opErr) && opErr.Op == "proxyconnect":
		// The handshake with the proxy itself: net/http leaves one with the
		// server behind it unwrapped.
		return failProxyCert
	case errors.As(err, &unknown):
		return failUntrusted
	case errors.As(err, &certErr), errors.As(err, &invalid), errors.As(err, &host),
		errors.As(err, &recErr), errors.As(err, &alert):
		return failTLS
	case errors.As(err, &dnsErr):
		if dnsErr.IsNotFound {
			return failNoHost
		}
		return failDNS
	case errors.As(err, &proxyAnswer):
		return proxyAnswerClass(proxyAnswer.status)
	case errors.As(err, &opErr) && opErr.Op == "proxyconnect":
		return failProxy
	case errors.As(err, &opErr) && opErr.Op == "socks connect":
		return socksClass(opErr.Err)
	case errnoIn(err, refusedErrnos):
		return failRefused
	case errnoIn(err, resetErrnos):
		return failReset
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return failClosed
	case errors.As(err, &netErr) && netErr.Timeout(), errnoIn(err, timeoutErrnos):
		return failTimeout
	case http2Refusal(err):
		return failReset
	}
	return failOther
}

// proxyAnswerClass is the class of a proxy's CONNECT refusal: a proxy that
// failed on its side, a status retryStatus accepts, is worth a retry; one
// that refused the tunnel, its login for one, is not.
func proxyAnswerClass(status int) failure {
	if retryStatus(status) {
		return failProxy
	}
	return failProxyRefused
}

// socksTransient are the SOCKS5 replies (RFC 1928 section 6) of a proxy or
// a path that failed for now; a refused login, a ruleset's denial and an
// unsupported command are answers a retry repeats. net/http's SOCKS
// errors are unexported, so their text is matched, never printed.
var socksTransient = []string{
	"general SOCKS server failure", "network unreachable", "host unreachable", "connection refused", "TTL expired",
}

func socksClass(err error) failure {
	var netErr net.Error
	switch {
	case err == nil:
		return failProxyRefused
	case errors.As(err, &netErr) && netErr.Timeout():
		return failTimeout
	case slices.ContainsFunc(socksTransient, func(s string) bool { return strings.Contains(err.Error(), s) }),
		errnoIn(err, refusedErrnos), errnoIn(err, resetErrnos), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		// A reply cut short by a closed connection is a proxy failing for now.
		return failProxy
	}
	return failProxyRefused
}

func errnoIn(err error, errnos []syscall.Errno) bool {
	for _, e := range errnos {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// http2Refusal reports an HTTP/2 GOAWAY or refused stream: net/http's
// HTTP/2 errors are unexported, so their text is the only mark. The text
// is matched, never printed.
func http2Refusal(err error) bool {
	s := err.Error()
	return strings.Contains(s, "http2: server sent GOAWAY") || strings.Contains(s, "REFUSED_STREAM")
}

// readLimited reads body up to limit bytes; a body past the limit is
// errTooLarge, never a cut answer that reads as whole.
func readLimited(body io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errTooLarge
	}
	return data, nil
}
