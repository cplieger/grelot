package client

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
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
	a, _ := newTestAPI(t, srv.URL+"/sentinel-path-Zq9", "v1.1.0")
	for _, r := range []*Request{
		{Method: http.MethodGet, Path: "/api/me"},
		{Method: http.MethodPost, Path: "/api/posts", Body: map[string]string{}, Check: "x"},
	} {
		_, err := a.Do(t.Context(), r, nil)
		if !errors.Is(err, ErrPlainHTTP) || strings.Contains(err.Error(), "sentinel") {
			t.Errorf("%s %s: err = %v, want ErrPlainHTTP, which quotes no part of the URL", r.Method, r.Path, err)
		}
	}
	if got := n.Load(); got != 0 {
		t.Fatalf("the server took %d requests, want none", got)
	}
	if _, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/version", Anonymous: true}, nil); err != nil || n.Load() != 1 {
		t.Errorf("an anonymous read: err %v, %d requests, want it sent", err, n.Load())
	}
}

// chainSpec is a test server's certificates: the names its serving
// certificate carries, when that certificate ends, and whether the server
// sends its root after it.
type chainSpec struct {
	ips      []net.IP
	dns      []string
	leafEnd  time.Duration
	sendRoot bool
}

// testCA is a root and the serving certificate it signs, as a test server
// presents them.
type testCA struct {
	root *x509.Certificate
	tls  tls.Certificate
}

func newKey(t testing.TB) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// newTestCA is a root and a serving certificate for 127.0.0.1, both sent.
func newTestCA(t testing.TB) *testCA {
	t.Helper()
	return newChain(t, chainSpec{ips: []net.IP{net.IPv4(127, 0, 0, 1)}, sendRoot: true})
}

// newChain is a root named "test root" and a serving certificate it signs,
// as spec says; a zero leafEnd is an hour from now.
func newChain(t testing.TB, spec chainSpec) *testCA {
	t.Helper()
	rootKey, leafKey := newKey(t), newKey(t)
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
	end := spec.leafEnd
	if end == 0 {
		end = time.Hour
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "grelot"}, NotBefore: now.Add(-2 * time.Hour), NotAfter: now.Add(end),
		IPAddresses: spec.ips, DNSNames: spec.dns, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, root, &leafKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	chain := [][]byte{leafDER}
	if spec.sendRoot {
		chain = append(chain, rootDER)
	}
	return &testCA{root: root, tls: tls.Certificate{Certificate: chain, PrivateKey: leafKey}}
}

// leafCert is the serving certificate ca's server presents.
func (ca *testCA) leafCert(t *testing.T) *x509.Certificate {
	t.Helper()
	c, err := x509.ParseCertificate(ca.tls.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// pemOf is certs as PEM, the form of the server's trust bundle.
func pemOf(certs ...*x509.Certificate) string {
	var b bytes.Buffer
	for _, c := range certs {
		_ = pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
	}
	return b.String()
}

// serveTLS starts a counting HTTPS test server presenting cert.
func serveTLS(t *testing.T, cert tls.Certificate, n *atomic.Int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(countingHandler(n))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

// A loopback https server is trusted only through the certificates pin:
// holds, as Go verifies a chain against its roots: the server's root
// whether or not the server sends it, a bundle holding it beside the next
// root, or a self-signed serving certificate. A root with the same name
// and another key, another root, an expired serving certificate and no pin
// are refused before any request reaches the server, each with its reason
// class and never the certificate.
func TestDo_verifiesTheServerUnderThePin(t *testing.T) {
	ca := newTestCA(t)
	rootOnly := newChain(t, chainSpec{ips: []net.IP{net.IPv4(127, 0, 0, 1)}})
	expired := newChain(t, chainSpec{ips: []net.IP{net.IPv4(127, 0, 0, 1)}, leafEnd: -time.Minute, sendRoot: true})
	other := newTestCA(t)
	selfSigned := httptest.NewUnstartedServer(nil)
	selfSigned.StartTLS()
	selfSigned.Close()
	for _, c := range []struct {
		name, pin string
		cert      tls.Certificate
		want      string
	}{
		{"the root, sent by the server", pemOf(ca.root), ca.tls, ""},
		{"the root, not sent by the server", pemOf(rootOnly.root), rootOnly.tls, ""},
		{"a bundle of the next root and this one", pemOf(other.root, ca.root), ca.tls, ""},
		{"a bundle of this root and the next one", pemOf(ca.root, other.root), ca.tls, ""},
		{"a bundle whose second root signs the server", pemOf(ca.root, other.root), other.tls, ""},
		{"a self-signed serving certificate", pemOf(selfSigned.Certificate()), selfSigned.TLS.Certificates[0], ""},
		{"a root of the same name and another key", pemOf(other.root), ca.tls, "its certificate does not chain to any certificate pin holds"},
		{"an expired serving certificate", pemOf(expired.root), expired.tls, "its certificate has expired or is not valid yet"},
		{"no pin", "", ca.tls, "its certificate does not chain to a system root"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var n atomic.Int64
			srv := serveTLS(t, c.cert, &n)
			a, err := NewAPI(&Config{Server: srv.URL, Token: "test-token", Pin: c.pin}, "v1.1.0", t.TempDir(), env())
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range []*Request{
				{Method: http.MethodGet, Path: "/api/me"},
				{Method: http.MethodPost, Path: "/api/posts", Body: map[string]string{}, Check: "x"},
			} {
				_, err = a.Do(t.Context(), r, nil)
				if c.want == "" && err != nil {
					t.Errorf("%s: err = %v, want it taken", r.Path, err)
				}
				if c.want != "" && (err == nil || !strings.Contains(err.Error(), "the server "+strings.TrimPrefix(srv.URL, "https://")+" failed its certificate check: "+c.want)) {
					t.Errorf("%s: err = %v, want the reason %q", r.Path, err, c.want)
				}
				if err != nil && strings.Contains(err.Error(), "BEGIN") {
					t.Errorf("%s: err = %v quotes a certificate", r.Path, err)
				}
			}
			want := int64(0)
			if c.want == "" {
				want = 2
			}
			if n.Load() != want {
				t.Errorf("the server took %d requests, want %d", n.Load(), want)
			}
		})
	}
}

// A pin of a root that also signs certificates for other names trusts
// only the one naming the configured host, by its IP address or by its
// name, and a refusal says which name was missing.
func TestDo_thePinnedServerMustNameTheHost(t *testing.T) {
	for _, c := range []struct {
		name, host string
		spec       chainSpec
		want       string
	}{
		{"an IP server with a leaf for a name only", "127.0.0.1", chainSpec{dns: []string{"localhost"}}, "its certificate names no IP address 127.0.0.1"},
		{"an IP server with a leaf for its IP", "127.0.0.1", chainSpec{ips: []net.IP{net.IPv4(127, 0, 0, 1)}}, ""},
		{"a named server with a leaf for another name", "localhost", chainSpec{dns: []string{"other.example"}}, "its certificate does not name localhost"},
		{"a named server with a leaf for its name", "localhost", chainSpec{dns: []string{"localhost"}}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			ca := newChain(t, c.spec)
			var n atomic.Int64
			srv := serveTLS(t, ca.tls, &n)
			_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
			a, err := NewAPI(&Config{Server: "https://" + net.JoinHostPort(c.host, port), Token: "test-token", Pin: pemOf(ca.root)}, "v1.1.0", t.TempDir(), env())
			if err != nil {
				t.Fatal(err)
			}
			_, err = a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/me"}, nil)
			if c.want == "" && (err != nil || n.Load() != 1) || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || n.Load() != 0) {
				t.Errorf("err = %v, %d requests, want %q", err, n.Load(), c.want)
			}
		})
	}
}

// fingerprint is the SHA-256 of c's DER in hex, the pin form older clients
// read.
func fingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	return hex.EncodeToString(sum[:])
}

// parsePin takes PEM certificates alone, whitespace around them allowed,
// and refuses anything else with a fixed error that quotes no part of it:
// the fingerprint form, a private key beside a certificate, text around a
// block, a block with PEM headers or with bytes that are no certificate.
func TestParsePin(t *testing.T) {
	ca, next := newTestCA(t), newTestCA(t)
	one, two := pemOf(ca.root), pemOf(ca.root, next.root)
	for _, c := range []struct {
		name, pin string
		want      int
	}{
		{"one certificate", one, 1},
		{"a bundle of two", two, 2},
		{"whitespace around and between", "\n  " + strings.Replace(two, "-----\n-----", "-----\n\n\t-----", 1) + "\n\n", 2},
	} {
		if certs, err := parsePin(c.pin); err != nil || len(certs) != c.want {
			t.Errorf("%s: %d certificates, %v, want %d", c.name, len(certs), err, c.want)
		}
	}
	keyBlock := string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: []byte("not-a-real-key-7Hq2")}))
	headers := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: map[string]string{"Note": "x"}, Bytes: ca.root.Raw}))
	notDER := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not-a-certificate-7Hq2")}))
	fp := fingerprint(ca.root)
	for _, c := range []struct {
		name, pin string
		want      error
	}{
		{"empty", "", errPinNotPEM},
		{"a fingerprint", fp, errPinNotPEM},
		{"a fingerprint with colons", strings.ToUpper(fp[:2] + ":" + fp[2:4]), errPinNotPEM},
		{"text before the block", "root:\n" + one, errPinNotPEM},
		{"text after the block", one + "end\n", errPinNotPEM},
		{"text between the blocks", one + "next:\n" + pemOf(next.root), errPinNotPEM},
		{"a key alone", keyBlock, errPinNotCertificate},
		{"a key after the certificate", one + keyBlock, errPinNotCertificate},
		{"a block with headers", headers, errPinNotPEM},
		{"a block that is no certificate", notDER, errPinNotPEM},
		{"a block cut short", one[:len(one)-10], errPinNotPEM},
		{"a cut-off block before a whole one", "-----BEGIN CERTIFICATE-----\nMIIB7Hq2\n" + one, errPinNotPEM},
		{"a cut-off key before a whole certificate", "-----BEGIN EC PRIVATE KEY-----\nMHcC7Hq2\n" + one, errPinNotPEM},
	} {
		// The whole fixed text, so no part of the input can ride on it.
		if _, err := parsePin(c.pin); err == nil || err.Error() != c.want.Error() {
			t.Errorf("%s: err = %v, want exactly %v", c.name, err, c.want)
		}
	}
}

// A config whose pin: is the fingerprint form, or is present and empty or
// null, which would otherwise trust the system's roots, is refused with the
// fixed error that says where the bundle is; one holding the bundle as a
// YAML block is taken, and one with no pin: key trusts the system's roots.
func TestLoadConfig_readsThePinAsABundle(t *testing.T) {
	ca := newTestCA(t)
	const base = "server: https://127.0.0.1:9737\ntoken: test-token\n"
	for _, c := range []struct{ name, pin string }{
		{"a fingerprint", "pin: " + fingerprint(ca.root) + "\n"},
		{"an empty value", "pin: \"\"\n"},
		{"a null value", "pin:\n"},
		{"an explicit null", "pin: null\n"},
		{"an empty block", "pin: |\nhost: box\n"},
		{"an alias of an empty value", "host: &empty \"\"\npin: *empty\n"},
		{"an empty pin through a key alias", "host: &k pin\n*k : \"\"\n"},
		{"an empty pin through a merge", "<<: {pin: ''}\n"},
		{"a binary value", "pin: !!binary c2VjcmV0\n"},
		{"a tagged key", "!!str pin: \"\"\n"},
	} {
		dir := writeConfig(t, base+c.pin, 0o600)
		if _, err := LoadConfig(dir, env(), noHostname); !errors.Is(err, errPinNotPEM) || strings.Contains(err.Error(), fingerprint(ca.root)[:8]) {
			t.Errorf("%s: err = %v, want the pin refused unquoted", c.name, err)
		}
	}
	for _, c := range []struct{ name, extra string }{
		{"no pin key", ""},
		{"an anchor named pin on another key", "host: &pin box\n"},
	} {
		if cfg, err := LoadConfig(writeConfig(t, base+c.extra, 0o600), env(), noHostname); err != nil || cfg.Pin != "" {
			t.Errorf("%s: %+v, %v, want an unpinned config", c.name, cfg, err)
		}
	}
	flow := writeConfig(t, "{server: \"https://127.0.0.1:9737\", token: test-token, pin: ''} # empty\n", 0o600)
	if _, err := LoadConfig(flow, env(), noHostname); !errors.Is(err, errPinNotPEM) {
		t.Errorf("a flow mapping with an empty pin: err = %v, want the pin refused", err)
	}
	if _, err := LoadConfig(writeConfig(t, base+"pin: \"\"\npin: \"\"\n", 0o600), env(), noHostname); err == nil {
		t.Error("a duplicate pin key: taken, want it refused")
	}
	dir := writeConfig(t, base+yamlPin(pemOf(ca.root)), 0o600)
	cfg, err := LoadConfig(dir, env(), noHostname)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parsePin(cfg.Pin); err != nil {
		t.Errorf("the loaded pin: %v", err)
	}
}

// A two-root bundle with text inserted before, between or after its blocks
// is taken exactly when that text is only whitespace. Text holding "-----"
// could frame a block of its own, which the unit tests cover.
func FuzzParsePin(f *testing.F) {
	ca, next := newTestCA(f), newTestCA(f)
	blocks := []string{pemOf(ca.root), pemOf(next.root)}
	for i, s := range []string{"", " \n\t", "x", "root:", fingerprint(ca.root), "\u00a0", "\xff"} {
		f.Add(s, uint8(i))
	}
	f.Fuzz(func(t *testing.T, junk string, at uint8) {
		if strings.Contains(junk, "-----") {
			t.Skip()
		}
		parts := []string{"", blocks[0], "", blocks[1], ""}
		parts[2*(int(at)%3)] = junk
		certs, err := parsePin(strings.Join(parts, ""))
		if blank := strings.TrimSpace(junk) == ""; blank != (err == nil) || (err == nil && len(certs) != 2) {
			t.Fatalf("junk %q at %d: %d certificates, err %v", junk, at%3, len(certs), err)
		}
	})
}

// A pin is refused where it cannot hold: for a plain http server, through
// an https:// proxy, whose handshake would run under the pin, and for a
// server URL that names no host. No refusal suggests an http:// proxy,
// which would carry the CONNECT and a proxy credential in clear. An
// http:// proxy, an https:// proxy the no-proxy setting skips for the
// server, and an unpinned client are taken.
func TestNewAPI_refusesAPinThatCannotHold(t *testing.T) {
	pin := pemOf(newTestCA(t).root)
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
		{env(), "a fingerprint", "https://grelot.example:9737", strings.Repeat("ab", 32), "pin is not the server's trust bundle"},
		{env("HTTPS_PROXY", "http://proxy.example:3128"), "an http proxy", "https://grelot.example:9737", pin, ""},
		{env("HTTPS_PROXY", "https://proxy.example:3128", "NO_PROXY", "grelot.example"), "an https proxy the server skips", "https://grelot.example:9737", pin, ""},
		{env("HTTPS_PROXY", "https://proxy.example:3128"), "an https proxy and no pin", "https://grelot.example:9737", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := NewAPI(&Config{Server: c.server, Token: "test-token", Pin: c.pin}, "v1.1.0", t.TempDir(), c.lookup)
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("err = %v, want %q", err, c.want)
			}
			if err != nil && strings.Contains(err.Error(), "http://") {
				t.Errorf("err = %v suggests an http:// URL", err)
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
	_, kept, err := pinned("https://grelot.example:9737", pemOf(newTestCA(t).root), selector)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got, err := kept(&http.Request{URL: &url.URL{Scheme: "https", Host: "other.example"}}); err != nil || got != first {
			t.Errorf("kept proxy = %v, %v, want %v", got, err, first)
		}
	}
}

// PinExpiry warns about the pinned certificate that ends first once it
// ends within 30 days, or has ended, by its subject and date, and is quiet
// otherwise and with no pin.
func TestConfig_PinExpiry(t *testing.T) {
	later := selfSigned(t, "later root", 48*time.Hour)
	first := selfSigned(t, "first root", time.Hour)
	end := first.NotAfter
	bundle := &Config{Pin: pemOf(later, first)}
	for _, c := range []struct {
		name string
		cfg  *Config
		now  time.Time
		want string
	}{
		{"31 days ahead", bundle, end.Add(-31 * 24 * time.Hour), ""},
		{"29 days ahead", bundle, end.Add(-29 * 24 * time.Hour), `the pinned certificate "CN=first root" ends on ` + end.UTC().Format(time.DateOnly) + " UTC"},
		{"ended", bundle, end.Add(time.Hour), `the pinned certificate "CN=first root" ends on`},
		{"no pin", &Config{}, end, ""},
	} {
		got := c.cfg.PinExpiry(c.now)
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s: PinExpiry = %q, want %q", c.name, got, c.want)
		}
		if strings.Contains(got, "BEGIN") {
			t.Errorf("%s: PinExpiry = %q quotes the certificate", c.name, got)
		}
	}
}

// selfSigned is a self-signed CA certificate named cn that ends after end.
func selfSigned(t *testing.T, cn string, end time.Duration) *x509.Certificate {
	t.Helper()
	key := newKey(t)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: cn}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(end),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return c
}

// certReason names each class Go's verifier reports, an IPv6 address with
// a zone as an address, and says nothing for any other failure.
func TestCertReason(t *testing.T) {
	verify := func(err error) error { return &tls.CertificateVerificationError{Err: err} }
	zonedMiss := newChain(t, chainSpec{dns: []string{"localhost"}}).leafCert(t).VerifyHostname("fe80::1%eth0")
	if _, ok := errors.AsType[x509.HostnameError](zonedMiss); !ok {
		t.Fatalf("VerifyHostname = %v, want a HostnameError", zonedMiss)
	}
	for _, c := range []struct {
		name string
		err  error
		host string
		pin  bool
		want string
	}{
		{"expired", verify(x509.CertificateInvalidError{Reason: x509.Expired}), "h.example", true, "its certificate has expired or is not valid yet"},
		{"another invalid reason", verify(x509.CertificateInvalidError{Reason: x509.IncompatibleUsage}), "h.example", true, "its certificate is not valid for this use"},
		{"a name", verify(x509.HostnameError{Host: "h.example"}), "h.example", true, "its certificate does not name h.example"},
		{"an IPv4 address", verify(x509.HostnameError{Host: "192.0.2.1"}), "192.0.2.1", true, "its certificate names no IP address 192.0.2.1"},
		{"a zoned IPv6 address", verify(zonedMiss), "fe80::1%eth0", true, "its certificate names no IP address fe80::1: add the address"},
		{"unknown authority, pinned", verify(x509.UnknownAuthorityError{}), "h.example", true, "does not chain to any certificate pin holds; check that pin holds the server's current bundle and that the server sends its intermediates"},
		{"an unhandled critical extension", verify(x509.UnhandledCriticalExtension{}), "h.example", true, "its certificate failed Go's verification"},
		{"unknown authority, unpinned", verify(x509.UnknownAuthorityError{}), "h.example", false, "does not chain to a system root"},
		{"no system roots", verify(x509.SystemRootsError{}), "h.example", false, "this system has no root certificates"},
		{"not a certificate failure", errors.New("connection refused"), "h.example", false, ""},
	} {
		if got := certReason(c.err, c.host, c.pin); c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("%s: certReason = %q, want %q", c.name, got, c.want)
		}
	}
}

// A failed handshake with an https:// proxy is the proxy's, so it names no
// certificate reason for the server: here the proxy is a TLS server no
// system root signs. A server's own failed check through a proxy still
// names its reason: here a pin of another root through the http stub proxy.
func TestDo_namesTheCertificateReasonOfTheHopThatFailed(t *testing.T) {
	var n atomic.Int64
	proxy := serveTLS(t, newTestCA(t).tls, &n)
	a, err := NewAPI(&Config{Server: "https://grelot.example:9737", Token: "test-token"}, "v1.1.0", t.TempDir(), env("HTTPS_PROXY", proxy.URL))
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/me"}, nil)
	pce, isProxy := httpclient.ProxyConnectErrorOf(err)
	if ue, ok := errors.AsType[*UnreachableError](err); !ok || !isProxy || pce.ProxyConnectReason() != httpclient.ProxyTLSFailed || ue.Cert != "" {
		t.Errorf("err = %v, want the proxy's TLS failure with no certificate reason", err)
	}

	ca := newChain(t, chainSpec{dns: []string{"grelot.example"}, sendRoot: true})
	srv := serveTLS(t, ca.tls, &n)
	stub := newStubProxy(t, srv.Listener.Addr().String())
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	a, err = NewAPI(&Config{Server: "https://" + net.JoinHostPort("grelot.example", port), Token: "test-token", Pin: pemOf(newTestCA(t).root)}, "v1.1.0", t.TempDir(), env("HTTPS_PROXY", stub.srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/me"}, nil)
	if err == nil || !strings.Contains(err.Error(), "failed its certificate check: its certificate does not chain to any certificate pin holds") || len(stub.seen()) == 0 {
		t.Errorf("err = %v, proxy asked %v, want the server's reason through the proxy", err, stub.seen())
	}
	if got := n.Load(); got != 0 {
		t.Errorf("the servers took %d requests, want none", got)
	}
}

// Through an https:// proxy the client trusts, a server whose certificate
// chains to no trusted root keeps its reason: only the proxy's own failed
// handshake drops it. The swapped newTransport trusts the proxy's
// certificate alone, so this test must not run in parallel.
func TestDo_keepsTheServerReasonThroughATrustedTLSProxy(t *testing.T) {
	var n atomic.Int64
	srv := serveTLS(t, newChain(t, chainSpec{dns: []string{"grelot.example"}, sendRoot: true}).tls, &n)
	stub := newStubProxyTLS(t, srv.Listener.Addr().String())
	roots := x509.NewCertPool()
	roots.AddCert(stub.srv.Certificate())
	orig := newTransport
	t.Cleanup(func() { newTransport = orig })
	newTransport = func(opts ...httpclient.TransportOption) *http.Transport {
		tr := orig(opts...)
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		} else {
			tr.TLSClientConfig = tr.TLSClientConfig.Clone()
		}
		tr.TLSClientConfig.RootCAs = roots
		return tr
	}
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	a, err := NewAPI(&Config{Server: "https://" + net.JoinHostPort("grelot.example", port), Token: "test-token"}, "v1.1.0", t.TempDir(), env("HTTPS_PROXY", stub.srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/me"}, nil)
	ue, ok := errors.AsType[*UnreachableError](err)
	if !ok || ue.Cert != "its certificate does not chain to a system root: for a private one, set pin: to the server's trust bundle" || len(stub.seen()) == 0 {
		t.Errorf("err = %v, proxy asked %v, want the server's reason through the trusted proxy", err, stub.seen())
	}
	if got := n.Load(); got != 0 {
		t.Errorf("the server took %d requests, want none", got)
	}
}

// A refused redirect names its target's origin, scheme and host, and
// nothing else of it: a user, path, query or fragment can carry a
// credential or a signature. A Location with no origin names none.
func TestDo_aRefusedRedirectNamesNoCredential(t *testing.T) {
	for _, c := range []struct{ location, want string }{
		{"https://agent:sentinel-pw-3Rk@other.example/p?sig=sentinel-sig-3Rk#sentinel-frag-3Rk", "a redirect to https://other.example, which"},
		{"https://other.example/sentinel-path-3Rk/%73entinel-3Rk", "a redirect to https://other.example, which"},
		{"/sentinel-rel-3Rk?sig=sentinel-3Rk", "a redirect, which"},
		{"?sig=sentinel-3Rk", "a redirect, which"},
		{"mailto:sentinel-3Rk@other.example", "a redirect, which"},
		{"https://:8443/sentinel-3Rk", "a redirect, which"},
		{"https://[fe80::1%25eth0]:8443/sentinel-3Rk", "a redirect to https://[fe80::1%25eth0]:8443, which"},
	} {
		f := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", c.location)
			w.WriteHeader(http.StatusFound)
		})
		a, _ := newTestAPI(t, f.srv.URL, "v1.1.0")
		_, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/me"}, nil)
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "3Rk") || strings.Contains(err.Error(), "agent") {
			t.Errorf("Location %q: err = %v, want %q and no part of the rest", c.location, err, c.want)
		}
	}
}

// No Go file of the module, its tests included, sets a field that replaces
// or skips Go's own certificate verification: a pin only chooses the roots
// it checks against. The check reads the syntax tree, so a comment naming
// a field is no use of it.
func TestModule_neverOverridesCertificateVerification(t *testing.T) {
	err := filepath.WalkDir(filepath.Join("..", ".."), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && slices.Contains([]string{"InsecureSkipVerify", "VerifyConnection", "VerifyPeerCertificate"}, id.Name) {
				t.Errorf("%s uses %s", path, id.Name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
