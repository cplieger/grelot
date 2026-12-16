package client

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// errPinNotPEM is a pin: that is not PEM certificates, the fingerprint
// form older clients read included. No refusal quotes the value.
var errPinNotPEM = errors.New("pin is not the server's trust bundle: copy the whole of tls-public/bundle.pem from the server's data folder into pin: as a YAML block (pin: |), BEGIN and END lines included")

// errPinNotCertificate is a PEM block in pin: that holds something other
// than a certificate, such as the root's private key from the server's tls
// folder.
var errPinNotCertificate = errors.New("pin holds a PEM block that is not a certificate, such as a private key: copy tls-public/bundle.pem, never a file from the server's tls folder, and if a key left the server, rotate it there")

// parsePin reads pin: as the certificates the client trusts, such as the
// trust bundle the server writes: its live root and, while a rotation is
// staged, the next one. Each block must be a certificate with no PEM
// headers, and nothing but whitespace may stand around the blocks.
func parsePin(s string) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	for rest := strings.TrimSpace(s); rest != ""; {
		if !strings.HasPrefix(rest, "-----BEGIN ") {
			return nil, errPinNotPEM
		}
		block, next := pem.Decode([]byte(rest))
		if block == nil {
			return nil, errPinNotPEM
		}
		if block.Type != "CERTIFICATE" {
			return nil, errPinNotCertificate
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil || len(block.Headers) != 0 {
			return nil, errPinNotPEM
		}
		certs = append(certs, c)
		rest = strings.TrimSpace(string(next))
	}
	// pem.Decode skips a block it cannot frame and reads on, so a cut-off
	// block before a whole one would pass unnoticed.
	if len(certs) == 0 || strings.Count(s, "-----BEGIN ") != len(certs) {
		return nil, errPinNotPEM
	}
	return certs, nil
}

// pinned is the TLS config that trusts only pin's certificates, under Go's
// own verification of the chain, its dates and the server URL's host, and
// the proxy the client keeps. A pin is refused where it cannot hold:
//   - The server must be https: a pin over http would send anonymous reads
//     in clear.
//   - Go runs an https:// proxy's handshake under this config too, so the
//     proxy's own certificate would be checked against the pin.
//
// The proxy kept is the one proxy chose for the server URL, fixed for every
// request, so no request reaches a proxy this check did not see.
func pinned(server, rawPin string, proxy func(*http.Request) (*url.URL, error)) (*tls.Config, func(*http.Request) (*url.URL, error), error) {
	certs, err := parsePin(rawPin)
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
	chosen, err := proxy(&http.Request{URL: u})
	if err != nil {
		// Never quoted: a proxy setting can hold a credential.
		return nil, nil, errors.New("the proxy setting for the server cannot be read")
	}
	if chosen != nil && chosen.Scheme == schemeHTTPS {
		return nil, nil, errors.New("pin cannot be used through an https:// proxy, since the proxy's own certificate would be checked against the pin: list the server's host in no_proxy when it is set and not empty, otherwise in NO_PROXY, or remove pin: and serve a certificate a system root signs")
	}
	roots := x509.NewCertPool()
	for _, c := range certs {
		roots.AddCert(c)
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}, func(*http.Request) (*url.URL, error) { return chosen, nil }, nil
}

// pinNotice is how far ahead of a pinned certificate's end the client
// warns.
const pinNotice = 30 * 24 * time.Hour

// PinExpiry is the warning for the pinned certificate that ends first when
// it ends within 30 days of now, or has ended, and "" otherwise. It names
// the certificate's subject and end date, never the certificate.
func (c *Config) PinExpiry(now time.Time) string {
	certs, err := parsePin(c.Pin)
	if c.Pin == "" || err != nil {
		return ""
	}
	first := certs[0]
	for _, cert := range certs[1:] {
		if cert.NotAfter.Before(first.NotAfter) {
			first = cert
		}
	}
	if first.NotAfter.Sub(now) > pinNotice {
		return ""
	}
	return fmt.Sprintf("grelot: the pinned certificate %q ends on %s UTC: copy the server's tls-public/bundle.pem into pin: again when it stages its next root, and once more after the rotation completes",
		first.Subject.String(), first.NotAfter.UTC().Format(time.DateOnly))
}

// certReason is the reason class of a failed certificate check of host, or
// "" for any other failure; pin says what the chain was checked against.
// It never quotes the certificate.
func certReason(err error, host string, pin bool) string {
	invalid, isInvalid := errors.AsType[x509.CertificateInvalidError](err)
	_, isHost := errors.AsType[x509.HostnameError](err)
	switch {
	case isInvalid && invalid.Reason == x509.Expired:
		return "its certificate has expired or is not valid yet"
	case isHost && isIP(host):
		addr := netip.MustParseAddr(host).WithZone("")
		return "its certificate names no IP address " + addr.String() + ": add the address to the certificate, or reach the server by a name it carries"
	case isHost:
		return "its certificate does not name " + host
	case isInvalid:
		return "its certificate is not valid for this use, such as by its key usage or a name constraint"
	}
	if _, ok := errors.AsType[x509.SystemRootsError](err); ok {
		return "this system has no root certificates to check it against: install them, or set pin: to the server's trust bundle"
	}
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok && pin {
		return "its certificate does not chain to any certificate pin holds; check that pin holds the server's current bundle and that the server sends its intermediates"
	} else if ok {
		return "its certificate does not chain to a system root: for a private one, set pin: to the server's trust bundle"
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return "its certificate failed Go's verification"
	}
	return ""
}

// isIP reports whether host is an IP address, an IPv6 one with a zone
// included.
func isIP(host string) bool {
	_, err := netip.ParseAddr(host)
	return err == nil
}

// PlainHTTPError is a credentialed request refused before it is sent,
// since its server URL is plain http, which would carry the key in clear.
type PlainHTTPError struct {
	Server string
}

func (e *PlainHTTPError) Error() string {
	return fmt.Sprintf("grelot: the server %s is plain http, which would send this client's key in clear, loopback included: set server: https://<host>[:<port>], and pin: <the server's trust bundle> for a server whose certificate no public authority signs", e.Server)
}
