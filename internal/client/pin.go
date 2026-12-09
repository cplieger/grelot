package client

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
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
