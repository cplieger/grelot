package client

import (
	"crypto/ed25519"
	"crypto/fips140"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Pin is the SHA-256 of a certificate's DER, the fingerprint the server's
// admin socket prints for its serving certificate and its root.
type Pin [sha256.Size]byte

// ParsePin reads a fingerprint as 64 hex digits, in either case, with or
// without the colons between bytes that openssl and browsers print.
func ParsePin(s string) (Pin, error) {
	var p Pin
	h := strings.ReplaceAll(strings.TrimSpace(s), ":", "")
	if len(h) != 2*len(p) {
		return p, errors.New("pin is not a SHA-256 fingerprint: write the 64 hex digits the server's admin socket prints")
	}
	if _, err := hex.Decode(p[:], []byte(strings.ToLower(h))); err != nil {
		return p, errors.New("pin is not a SHA-256 fingerprint: write the 64 hex digits the server's admin socket prints")
	}
	return p, nil
}

// errPinMismatch is a server whose chain holds no certificate the pin
// names.
var errPinMismatch = errors.New("no certificate the server presented has the configured pin's fingerprint")

// pinned is pinnedTLS for the server URL's host and the proxy the client
// keeps, refused where the pin cannot hold.
//   - The server must be https: a pin over http would send anonymous reads
//     in clear.
//   - The pin replaces Go's certificate chain checks, so under a Go TLS
//     policy that restricts which chains TLS accepts the client would
//     connect past it.
//   - Go runs an https:// proxy's handshake under this config too, so the
//     proxy would be checked against the server's pin and its
//     Proxy-Authorization sent to a peer that proves only the server's
//     identity.
//
// The proxy kept is the one proxy chose for the server URL, fixed for every
// request, so no request reaches a proxy this check did not see.
func pinned(server, rawPin string, proxy func(*http.Request) (*url.URL, error)) (*tls.Config, func(*http.Request) (*url.URL, error), error) {
	pin, err := ParsePin(rawPin)
	if err != nil {
		return nil, nil, err
	}
	u, err := parseServer(server)
	if err != nil {
		return nil, nil, err
	}
	if u.Scheme != schemeHTTPS {
		return nil, nil, errors.New("pin needs an https server: set server: https://<host>[:<port>]")
	}
	if tlsPolicyRestricted() {
		return nil, nil, errors.New("pin cannot be used under FIPS 140-3 mode, a FIPS-only TLS build or a GODEBUG tlsauth setting, which restrict the certificate chains TLS accepts, since the pin replaces those checks: remove pin: and serve a certificate a system root signs")
	}
	chosen, err := proxy(&http.Request{URL: u})
	if err != nil {
		// Never quoted: a proxy setting can hold a credential.
		return nil, nil, errors.New("the proxy setting for the server cannot be read")
	}
	if chosen != nil && chosen.Scheme == schemeHTTPS {
		return nil, nil, errors.New("pin cannot be used through an https:// proxy, since the proxy's own certificate would be checked against the pin: name an http:// proxy, which receives the CONNECT and any proxy credential unencrypted while the connection to the server stays TLS under the pin; or list the server's host in no_proxy when it is set and not empty, otherwise in NO_PROXY; or remove pin: and serve a certificate a system root signs")
	}
	return pinnedTLS(pin, u.Hostname()), func(*http.Request) (*url.URL, error) { return chosen, nil }, nil
}

// tlsPolicyRestricted reports whether this process runs in FIPS 140-3 mode
// or under a TLS policy that refuses an Ed25519 certificate, as the effective
// GODEBUG tlsauth values no256ecc and pq do, and a BoringCrypto build that
// imports crypto/tls/fipsonly. Go fixes those settings at start and exposes no
// reader, so they are read by their effect on SupportsCertificate, which
// applies them; the key is fixed, since only its type is judged.
func tlsPolicyRestricted() bool {
	if fips140.Enabled() {
		return true
	}
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	cri := &tls.CertificateRequestInfo{Version: tls.VersionTLS13, SignatureSchemes: []tls.SignatureScheme{tls.Ed25519}}
	return cri.SupportsCertificate(&tls.Certificate{PrivateKey: key}) != nil
}

// pinnedTLS is a TLS config that trusts only a chain anchored at the
// certificate pin names, the root or the serving certificate itself, and
// checks the serving certificate's name against host, the configured
// server's host name or IP address, as the system verifier would.
func pinnedTLS(pin Pin, host string) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		// The handshake's own verification is replaced, not skipped:
		// VerifyConnection runs on every handshake, a resumed one included.
		InsecureSkipVerify: true, //nolint:gosec // VerifyConnection verifies the chain against the pin.
		VerifyConnection: func(cs tls.ConnectionState) error {
			return verifyPinned(pin, host, &cs)
		},
	}
}

// verifyPinned checks the name against host, never cs.ServerName: Go sends
// no SNI for an IP address, so ServerName is empty for one and x509 would
// check no name at all.
func verifyPinned(pin Pin, host string, cs *tls.ConnectionState) error {
	certs := cs.PeerCertificates
	if len(certs) == 0 {
		return errPinMismatch
	}
	var anchor *x509.Certificate
	inter := x509.NewCertPool()
	for _, c := range certs {
		if sha256.Sum256(c.Raw) == pin {
			anchor = c
		}
		inter.AddCert(c)
	}
	if anchor == nil {
		return errPinMismatch
	}
	roots := x509.NewCertPool()
	roots.AddCert(anchor)
	if _, err := certs[0].Verify(x509.VerifyOptions{DNSName: host, Roots: roots, Intermediates: inter}); err != nil {
		return fmt.Errorf("the server's certificate does not verify under the configured pin: %w", err)
	}
	return nil
}

// PlainHTTPError is a credentialed request refused before it is sent,
// since its server URL is plain http, which would carry the key in clear.
type PlainHTTPError struct {
	Server string
}

func (e *PlainHTTPError) Error() string {
	return fmt.Sprintf("grelot: the server %s is plain http, which would send this client's key in clear, loopback included: set server: https://<host>[:<port>], and pin: <fingerprint> for a server whose certificate no public authority signs", e.Server)
}
