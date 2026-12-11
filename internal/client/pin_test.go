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
// anything is sent, loopback included; only an anonymous read goes out
// (FA-8).
func TestDo_refusesACredentialedRequestOverPlainHTTP(t *testing.T) {
	var n atomic.Int64
	srv := httptest.NewServer(countingHandler(&n))
	t.Cleanup(srv.Close)
	a, _ := newTestAPI(t, srv.URL, "v1.1.0")
	for _, r := range []*Request{
		{Method: http.MethodGet, Path: "/api/v1/me"},
		{Method: http.MethodPost, Path: "/api/v1/posts", Body: map[string]string{}, Keyed: &Keyed{Op: "posts.create", Check: "x"}},
	} {
		_, err := a.Do(t.Context(), r, nil)
		if _, ok := errors.AsType[*PlainHTTPError](err); !ok || !strings.Contains(err.Error(), "set server: https://") {
			t.Errorf("%s %s: err = %v, want a *PlainHTTPError", r.Method, r.Path, err)
		}
	}
	if got := n.Load(); got != 0 {
		t.Fatalf("the server took %d requests, want none", got)
	}
	if _, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/v1/version", Anonymous: true}, nil); err != nil || n.Load() != 1 {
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
// public root, is refused before any request reaches it (FA-8).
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
				{Method: http.MethodGet, Path: "/api/v1/me"},
				{Method: http.MethodPost, Path: "/api/v1/posts", Body: map[string]string{}, Keyed: &Keyed{Op: "posts.create", Check: "x"}},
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
			_, err = a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/v1/me"}, nil)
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
