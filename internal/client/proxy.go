package client

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The two schemes a proxy is chosen for.
const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

// proxyKeys are the proxy variables in the order proxyFunc reads them,
// each lowercase form first: it wins when set and not empty.
var proxyKeys = [3][2]string{
	{"http_proxy", "HTTP_PROXY"},
	{"https_proxy", "HTTPS_PROXY"},
	{"no_proxy", "NO_PROXY"},
}

// proxyFunc is the http.Transport Proxy the variables lookup holds name:
// http_proxy for an http request, https_proxy for an https one, both
// bypassed for localhost, a loopback address and every NO_PROXY match. A
// value that is not a proxy URL is refused, as "environment variable
// <name>: <reason>", naming the variable and never its value. The rules
// are go/envx's and go/httpclient's, which the client used before.
func proxyFunc(lookup func(string) (string, bool)) (func(*http.Request) (*url.URL, error), error) {
	var values, keys [3]string
	for i, pair := range proxyKeys {
		for _, k := range pair {
			if v, _ := lookup(k); v != "" {
				values[i], keys[i] = v, k
				break
			}
		}
	}
	httpProxy, err := parseProxy(values[0])
	if err != "" {
		return nil, proxyError(keys[0], err)
	}
	httpsProxy, err := parseProxy(values[1])
	if err != "" {
		return nil, proxyError(keys[1], err)
	}
	bypass, err := parseNoProxy(values[2])
	if err != "" {
		return nil, proxyError(keys[2], err)
	}
	return func(req *http.Request) (*url.URL, error) {
		var proxy *url.URL
		switch req.URL.Scheme {
		case schemeHTTPS:
			proxy = httpsProxy
		case schemeHTTP:
			proxy = httpProxy
		}
		if proxy == nil || bypass.direct(req.URL) {
			return nil, nil
		}
		return proxy, nil
	}, nil
}

func proxyError(key, reason string) error {
	return errors.New("environment variable " + key + ": " + reason)
}

// parseProxy reads a proxy URL, or answers why it is not one: an http,
// https, socks5 or socks5h URL with a host and an optional port, no path
// but "/", no query or fragment, and a login only a socks proxy may give
// a password with a colon in its user.
func parseProxy(v string) (u *url.URL, reason string) {
	if v == "" {
		return nil, ""
	}
	if !strings.Contains(v, "://") {
		return nil, "no_scheme"
	}
	u, err := url.Parse(v)
	switch {
	case err != nil:
		return nil, "unparsable"
	case !dialableScheme(u.Scheme):
		return nil, "unsupported_scheme"
	case u.Hostname() == "":
		return nil, "no_host"
	case !validProxyHost(u.Hostname()):
		return nil, "bad_host"
	case !validPort(u.Port()):
		return nil, "bad_port"
	case u.Path != "" && u.Path != "/":
		return nil, "has_path"
	case u.RawQuery != "" || u.ForceQuery:
		return nil, "has_query"
	case u.Fragment != "":
		return nil, "has_fragment"
	case !carriesLogin(u):
		return nil, "bad_userinfo"
	}
	return u, ""
}

func dialableScheme(s string) bool {
	switch s {
	case schemeHTTP, schemeHTTPS, "socks5", "socks5h":
		return true
	}
	return false
}

// validProxyHost reports whether h is an IP address or a DNS name whose
// labels are letters, digits, '-' and '_', not starting or ending with '-',
// and whose last label is not a number.
func validProxyHost(h string) bool {
	if _, err := netip.ParseAddr(h); err == nil {
		return true
	}
	name := strings.TrimSuffix(h, ".")
	if name == "" || len(name) > 253 {
		return false
	}
	labels := strings.Split(name, ".")
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' ||
			strings.Trim(l, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") != "" {
			return false
		}
	}
	last := labels[len(labels)-1]
	if digits, ok := strings.CutPrefix(strings.ToLower(last), "0x"); ok {
		return strings.Trim(digits, "0123456789abcdef") != ""
	}
	return strings.Trim(last, "0123456789") != ""
}

func validPort(p string) bool {
	if p == "" {
		return true
	}
	n, err := strconv.ParseUint(p, 10, 16)
	return err == nil && n != 0
}

// carriesLogin reports whether u's login can be sent: a socks proxy's user
// and password of 1 to 255 and at most 255 bytes, and an http proxy's user
// with no colon.
func carriesLogin(u *url.URL) bool {
	if u.User == nil {
		return true
	}
	user := u.User.Username()
	if u.Scheme == "socks5" || u.Scheme == "socks5h" {
		pass, _ := u.User.Password()
		return user != "" && len(user) <= 255 && len(pass) <= 255
	}
	return !strings.Contains(user, ":")
}

// noProxy is a parsed NO_PROXY: "*" for every host, or entries each an IP,
// a CIDR, or a domain with an optional port. A domain matches itself and
// every name under it; one written with a leading "." or "*." only the
// names under it.
type noProxy struct {
	cidrs   []netip.Prefix
	ips     []hostPort
	domains []domainMatch
	all     bool
}

type hostPort struct {
	ip   netip.Addr
	port string
}

type domainMatch struct {
	suffix string // with its leading "."
	port   string
	self   bool
}

// parseNoProxy reads NO_PROXY, or answers why it cannot: a name that is
// not ASCII, which the client cannot match the way the library's IDNA
// matching did, is refused rather than sending a request through the
// proxy it names.
func parseNoProxy(v string) (np noProxy, reason string) {
	// Every entry is checked before any is read, and before lowercasing,
	// which maps some letters that are not ASCII (U+212A) onto ASCII ones.
	if strings.ContainsFunc(v, func(r rune) bool { return r >= utf8.RuneSelf }) {
		return noProxy{}, "non_ascii_host"
	}
	for p := range strings.SplitSeq(v, ",") {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "*" {
			return noProxy{all: true}, ""
		}
		np.add(p)
	}
	return np, ""
}

// add reads one NO_PROXY entry, lowercased and trimmed; an empty or
// malformed one adds nothing.
func (np *noProxy) add(p string) {
	if p == "" {
		return
	}
	if prefix, err := netip.ParsePrefix(p); err == nil {
		// A server address is matched unmapped, so a mapped prefix is too.
		if a := prefix.Addr(); a.Is4In6() && prefix.Bits() >= 96 {
			prefix = netip.PrefixFrom(a.Unmap(), prefix.Bits()-96)
		}
		np.cidrs = append(np.cidrs, prefix.Masked())
		return
	}
	host, port, err := net.SplitHostPort(p)
	switch {
	case err != nil:
		host, port = p, ""
	case host == "":
		return
	}
	// A zoned entry matches nothing, as x/net's does: the server's address
	// is matched without its zone.
	if ip, err := netip.ParseAddr(host); err == nil && ip.Zone() == "" {
		np.ips = append(np.ips, hostPort{ip: ip.Unmap(), port: port})
		return
	}
	if strings.HasPrefix(host, "*.") {
		host = host[1:]
	}
	if host == "" {
		return
	}
	self := !strings.HasPrefix(host, ".")
	if self {
		host = "." + host
	}
	np.domains = append(np.domains, domainMatch{suffix: host, port: port, self: self})
}

// direct reports whether a request to u goes around the proxy.
func (np *noProxy) direct(u *url.URL) bool {
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		port = map[string]string{schemeHTTP: "80", schemeHTTPS: "443"}[u.Scheme]
	}
	if host == "localhost" {
		return true
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		// The server's zone names an interface: the address is matched without it.
		return np.directIP(ip.Unmap().WithZone(""), port)
	}
	if np.all {
		return true
	}
	return slices.ContainsFunc(np.domains, func(m domainMatch) bool {
		return (strings.HasSuffix(host, m.suffix) || (m.self && host == m.suffix[1:])) && (m.port == "" || m.port == port)
	})
}

// directIP is direct for an IP address: a loopback address, "*", a CIDR
// holding it, or an entry naming it and no other port.
func (np *noProxy) directIP(ip netip.Addr, port string) bool {
	if ip.IsLoopback() || np.all || slices.ContainsFunc(np.cidrs, func(c netip.Prefix) bool { return c.Contains(ip) }) {
		return true
	}
	return slices.ContainsFunc(np.ips, func(m hostPort) bool { return m.ip == ip && (m.port == "" || m.port == port) })
}
