package client

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// countingHandler answers 200 {} and counts the requests it took.
func countingHandler(n *atomic.Int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
}

// A request carrying the key to a plain http server is refused before
// anything is sent, loopback included; only an anonymous read goes out.
func TestDo_refusesACredentialedRequestOverPlainHTTP(t *testing.T) {
	var n atomic.Int64
	srv := httptest.NewServer(countingHandler(&n))
	t.Cleanup(srv.Close)
	a, _ := newTestAPI(t, srv.URL, "v1.1.0")
	for _, r := range []*Request{
		{Method: http.MethodGet, Path: "/api/me"},
		{Method: http.MethodPost, Path: "/api/posts", Body: map[string]string{}, Check: "x"},
	} {
		_, err := a.Do(t.Context(), r, nil)
		if _, ok := errors.AsType[*PlainHTTPError](err); !ok || !strings.Contains(err.Error(), "set server: https://") {
			t.Errorf("%s %s: err = %v, want a *PlainHTTPError", r.Method, r.Path, err)
		}
	}
	if got := n.Load(); got != 0 {
		t.Fatalf("the server took %d requests, want none", got)
	}
	if _, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/version", Anonymous: true}, nil); err != nil || n.Load() != 1 {
		t.Errorf("an anonymous read: err %v, %d requests, want it sent", err, n.Load())
	}
}

// testCA is a root and a serving certificate for 127.0.0.1 it signs.
type testCA struct {
	root, leaf *x509.Certificate
	tls        tls.Certificate
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	return newTestCAFor(t, []net.IP{net.IPv4(127, 0, 0, 1)}, nil)
}

// newTestCAFor is a root and a serving certificate for ips and dns.
func newTestCAFor(t *testing.T, ips []net.IP, dns []string) *testCA {
	t.Helper()
	key := func() *ecdsa.PrivateKey {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	rootKey, leafKey := key(), key()
	now := time.Now()
	rootTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test root"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, rootTmpl, rootTmpl, &rootKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	root, _ := x509.ParseCertificate(rootDER)
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "grelot"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		IPAddresses: ips, DNSNames: dns, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, root, &leafKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(leafDER)
	return &testCA{root: root, leaf: leaf, tls: tls.Certificate{Certificate: [][]byte{leafDER, rootDER}, PrivateKey: leafKey}}
}

func fingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	return hex.EncodeToString(sum[:])
}

// A loopback https server is trusted only under the pin: of its root or of
// its serving certificate. One outside the pin, or with no pin and no
// public root, is refused before any request reaches it.
func TestDo_verifiesTheServerUnderThePin(t *testing.T) {
	ca := newTestCA(t)
	var n atomic.Int64
	srv := httptest.NewUnstartedServer(countingHandler(&n))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{ca.tls}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	other := newTestCA(t)
	for _, c := range []struct {
		name, pin string
		ok        bool
	}{
		{"the root's pin", fingerprint(ca.root), true},
		{"the serving certificate's pin, with colons", strings.ToUpper(colons(fingerprint(ca.leaf))), true},
		{"another root's pin", fingerprint(other.root), false},
		{"no pin", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := n.Load()
			a, err := NewAPI(&Config{Server: srv.URL, Token: "test-token", Pin: c.pin}, "v1.1.0", t.TempDir(), env())
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range []*Request{
				{Method: http.MethodGet, Path: "/api/me"},
				{Method: http.MethodPost, Path: "/api/posts", Body: map[string]string{}, Check: "x"},
			} {
				_, err = a.Do(t.Context(), r, nil)
				if (err == nil) != c.ok {
					t.Errorf("%s: err = %v, want ok %v", r.Path, err, c.ok)
				}
			}
			if took := n.Load() - before; c.ok != (took == 2) || !c.ok && took != 0 {
				t.Errorf("the server took %d requests", took)
			}
		})
	}
}

// A pin of a root that also signs certificates for other names trusts
// only the one naming the configured host: Go sends no SNI for an IP
// address, so the name is checked against the configured server's host.
func TestDo_thePinnedServerMustNameTheHost(t *testing.T) {
	for _, c := range []struct {
		name, host string
		ca         *testCA
		ok         bool
	}{
		{"an IP server with a leaf for another name", "127.0.0.1", newTestCAFor(t, nil, []string{"other.example"}), false},
		{"an IP server with a leaf for its IP", "127.0.0.1", newTestCAFor(t, []net.IP{net.IPv4(127, 0, 0, 1)}, nil), true},
		{"a named server with a leaf for another name", "localhost", newTestCAFor(t, nil, []string{"other.example"}), false},
		{"a named server with a leaf for its name", "localhost", newTestCAFor(t, nil, []string{"localhost"}), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var n atomic.Int64
			srv := httptest.NewUnstartedServer(countingHandler(&n))
			srv.TLS = &tls.Config{Certificates: []tls.Certificate{c.ca.tls}, MinVersion: tls.VersionTLS12}
			srv.StartTLS()
			t.Cleanup(srv.Close)
			_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
			a, err := NewAPI(&Config{Server: "https://" + net.JoinHostPort(c.host, port), Token: "test-token", Pin: fingerprint(c.ca.root)}, "v1.1.0", t.TempDir(), env())
			if err != nil {
				t.Fatal(err)
			}
			_, err = a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/me"}, nil)
			if (err == nil) != c.ok || c.ok != (n.Load() == 1) {
				t.Errorf("err = %v, %d requests, want ok %v", err, n.Load(), c.ok)
			}
		})
	}
}

func colons(h string) string {
	var b strings.Builder
	for i := 0; i < len(h); i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(h[i : i+2])
	}
	return b.String()
}

func TestParsePin(t *testing.T) {
	good := strings.Repeat("ab", 32)
	for _, s := range []string{good, strings.ToUpper(good), colons(good), " " + good + " "} {
		if p, err := ParsePin(s); err != nil || hex.EncodeToString(p[:]) != good {
			t.Errorf("ParsePin(%q) = %x, %v", s, p, err)
		}
	}
	for _, s := range []string{"", good[:62], good + "ab", strings.Repeat("zz", 32), "sha256:" + good} {
		if _, err := ParsePin(s); err == nil {
			t.Errorf("ParsePin(%q) took it", s)
		}
	}
}

func TestLoadConfig_refusesABadPin(t *testing.T) {
	dir := writeConfig(t, "server: https://127.0.0.1:9737\ntoken: test-token\npin: nope\n", 0o600)
	if _, err := LoadConfig(dir, env(), noHostname); err == nil || !strings.Contains(err.Error(), "pin is not a SHA-256 fingerprint") {
		t.Errorf("err = %v, want the pin refused", err)
	}
}

// A pin ParsePin takes is the input's hex digits, colons, case and outer
// space removed.
func FuzzParsePin(f *testing.F) {
	good := strings.Repeat("ab", 32)
	for _, s := range []string{good, strings.ToUpper(good), colons(good), " " + good + " ", "", "sha256:" + good} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		p, err := ParsePin(s)
		if err != nil {
			return
		}
		if want := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), ":", "")); hex.EncodeToString(p[:]) != want {
			t.Fatalf("ParsePin(%q) = %x, want %s", s, p, want)
		}
	})
}

// A pin is refused where it cannot hold: for a plain http server, through
// an https:// proxy, whose handshake would run under the server's pin, and
// for a server URL that names no host. An http:// proxy, an https:// proxy
// the no-proxy setting skips for the server, and an unpinned client are
// taken.
func TestNewAPI_refusesAPinThatCannotHold(t *testing.T) {
	pin := strings.Repeat("ab", 32)
	for _, c := range []struct {
		lookup            func(string) (string, bool)
		name, server, pin string
		want              string
	}{
		{env(), "an http server", "http://grelot.example:9737", pin, "pin needs an https server"},
		{env("HTTPS_PROXY", "https://proxy.example:3128"), "an https proxy", "https://grelot.example:9737", pin, "through an https:// proxy"},
		{env("https_proxy", "https://proxy.example:3128"), "a lowercase https proxy", "https://grelot.example:9737", pin, "through an https:// proxy"},
		{env("HTTPS_PROXY", "https://proxy.example:3128", "no_proxy", "other.example", "NO_PROXY", "grelot.example"), "an https proxy NO_PROXY skips under a no_proxy that does not", "https://grelot.example:9737", pin, "through an https:// proxy"},
		{env(), "a port and no host", "https://:9737", pin, "not an http or https URL with a host"},
		{env(), "an empty query", "https://grelot.example:9737/?", pin, "not an http or https URL with a host"},
		{env(), "an empty fragment", "https://grelot.example:9737/#", pin, "not an http or https URL with a host"},
		{env("HTTPS_PROXY", "http://proxy.example:3128"), "an http proxy", "https://grelot.example:9737", pin, ""},
		{env("HTTPS_PROXY", "https://proxy.example:3128", "NO_PROXY", "grelot.example"), "an https proxy the server skips", "https://grelot.example:9737", pin, ""},
		{env("HTTPS_PROXY", "https://proxy.example:3128"), "an https proxy and no pin", "https://grelot.example:9737", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := NewAPI(&Config{Server: c.server, Token: "test-token", Pin: c.pin}, "v1.1.0", t.TempDir(), c.lookup)
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// Under a Go TLS policy that restricts the chains TLS accepts, set at the
// process's start, a pin, which replaces Go's chain checks, is refused; an
// unpinned client is not, since Go applies the policy to its handshakes
// itself. Under tlsauth=all with FIPS 140-3 mode off a pin is taken, and a
// GODEBUG changed after the start changes nothing. Each policy runs in a
// child of this test binary, each row naming both settings so a build
// default cannot stand in for the one under test.
func TestNewAPI_refusesAPinUnderARestrictedTLSPolicy(t *testing.T) {
	if want := os.Getenv("GRELOT_TEST_TLS_POLICY_CHILD"); want != "" {
		_, err := NewAPI(&Config{Server: "https://grelot.example:9737", Token: "test-token", Pin: strings.Repeat("ab", 32)}, "v1.1.0", t.TempDir(), env())
		refused := err != nil && strings.Contains(err.Error(), "restrict the certificate chains TLS accepts")
		if want == "refused" && !refused || want == "taken" && err != nil {
			t.Fatalf("pinned: err = %v, want %s", err, want)
		}
		if want == "taken" {
			// tlsauth is fixed at start, so setting it now changes nothing.
			t.Setenv("GODEBUG", "tlsauth=pq")
			if _, err := NewAPI(&Config{Server: "https://grelot.example:9737", Token: "test-token", Pin: strings.Repeat("ab", 32)}, "v1.1.0", t.TempDir(), env()); err != nil {
				t.Fatalf("pinned, GODEBUG changed after the start: %v", err)
			}
		}
		if _, err := NewAPI(&Config{Server: "https://grelot.example:9737", Token: "test-token"}, "v1.1.0", t.TempDir(), env()); err != nil {
			t.Fatalf("unpinned: %v", err)
		}
		return
	}
	for _, c := range []struct{ godebug, want string }{
		{"fips140=off,tlsauth=no256ecc", "refused"},
		{"fips140=off,tlsauth=pq", "refused"},
		{"fips140=on,tlsauth=all", "refused"},
		{"fips140=off,tlsauth=all", "taken"},
	} {
		t.Run(c.godebug, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestNewAPI_refusesAPinUnderARestrictedTLSPolicy$", "-test.count=1")
			cmd.Env = append(os.Environ(), "GRELOT_TEST_TLS_POLICY_CHILD="+c.want, "GODEBUG="+c.godebug)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("the child under GODEBUG=%s: %v\n%s", c.godebug, err, out)
			}
		})
	}
}

// The proxy a pinned client keeps is the one chosen when it was built, for
// every later request, whatever the selector would answer then.
func TestPinned_keepsTheProxyItChecked(t *testing.T) {
	first, _ := url.Parse("http://proxy.example:3128")
	later, _ := url.Parse("https://proxy.example:3128")
	calls := 0
	selector := func(*http.Request) (*url.URL, error) {
		calls++
		if calls == 1 {
			return first, nil
		}
		return later, nil
	}
	_, kept, err := pinned("https://grelot.example:9737", strings.Repeat("ab", 32), selector)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got, err := kept(&http.Request{URL: &url.URL{Scheme: "https", Host: "other.example"}}); err != nil || got != first {
			t.Errorf("kept proxy = %v, %v, want %v", got, err, first)
		}
	}
}
