package client

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// The rules port go/envx's and go/httpclient's proxy tests, and
// golang.org/x/net/http/httpproxy's NO_PROXY cases, which the client used.
func TestProxyFunc_choosesTheProxy(t *testing.T) {
	cases := []struct {
		name string
		env  []string
		url  string
		want string
	}{
		{"none set", nil, "https://grelot.example/v1/me", ""},
		{"https", []string{"HTTPS_PROXY", "http://p.example:3128"}, "https://grelot.example/v1/me", "http://p.example:3128"},
		{"http for an http server", []string{"HTTP_PROXY", "http://p.example:3128"}, "http://grelot.example/v1/me", "http://p.example:3128"},
		{"https proxy not for http", []string{"HTTPS_PROXY", "http://p.example:3128"}, "http://grelot.example/v1/me", ""},
		{"lowercase wins", []string{"https_proxy", "http://low.example:1", "HTTPS_PROXY", "http://up.example:1"}, "https://g.example/", "http://low.example:1"},
		{"an empty lowercase falls back", []string{"https_proxy", "", "HTTPS_PROXY", "http://up.example:1"}, "https://g.example/", "http://up.example:1"},
		{"socks5h", []string{"HTTPS_PROXY", "socks5h://p.example:1080"}, "https://g.example/", "socks5h://p.example:1080"},
		{"localhost bypasses", []string{"HTTPS_PROXY", "http://p.example:1"}, "https://localhost:9737/", ""},
		{"loopback bypasses", []string{"HTTPS_PROXY", "http://p.example:1"}, "https://127.0.0.1:9737/", ""},
		{"ipv6 loopback bypasses", []string{"HTTPS_PROXY", "http://p.example:1"}, "https://[::1]:9737/", ""},
		{"no_proxy star", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "*"}, "https://g.example/", ""},
		{"no_proxy domain and its names", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "example.com"}, "https://a.example.com/", ""},
		{"no_proxy domain itself", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "example.com"}, "https://example.com/", ""},
		{"no_proxy leading dot not the domain", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", ".example.com"}, "https://example.com/", "http://p.example:1"},
		{"no_proxy leading dot a name under it", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", ".example.com"}, "https://a.example.com/", ""},
		{"no_proxy star dot", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "*.example.com"}, "https://a.example.com/", ""},
		{"no_proxy star without its dot is no wildcard", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "*example.com"}, "https://example.com/", "http://p.example:1"},
		{"no_proxy suffix is not a domain", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "example.com"}, "https://badexample.com/", "http://p.example:1"},
		{"no_proxy port match", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "g.example:443"}, "https://g.example/", ""},
		{"no_proxy other port", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "g.example:9737"}, "https://g.example/", "http://p.example:1"},
		{"no_proxy cidr", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "198.51.100.0/24"}, "https://198.51.100.7/", ""},
		{"no_proxy ip", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "192.0.2.77"}, "https://192.0.2.77:9737/", ""},
		{"no_proxy ipv6 cidr holds a zoned server", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "fe80::/10"}, "https://[fe80::1%25eth0]:9737/", ""},
		{"no_proxy ipv6 names a zoned server", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "fe80::1"}, "https://[fe80::1%25eth0]/", ""},
		{"no_proxy ipv6 cidr not holding the server", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "fe80::/10"}, "https://[2001:db8::1]/", "http://p.example:1"},
		{"no_proxy ipv4-mapped cidr holds an ipv4 server", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "::ffff:198.51.100.0/120"}, "https://198.51.100.7/", ""},
		{"no_proxy ipv4-mapped cidr not holding the server", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "::ffff:198.51.100.0/120"}, "https://203.0.113.7/", "http://p.example:1"},
		{"no_proxy ipv4 cidr holds an ipv4-mapped server", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "198.51.100.0/24"}, "https://[::ffff:198.51.100.7]/", ""},
		{"no_proxy zoned entry matches nothing", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "::ffff:198.51.100.7%eth0"}, "https://198.51.100.7/", "http://p.example:1"},
		{"no_proxy bracketed ipv6 without a port matches nothing", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "[2001:db8::1]"}, "https://[2001:db8::1]/", "http://p.example:1"},
		{"no_proxy ipv6 with port", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", "[fd00::1]:9737"}, "https://[fd00::1]:9737/", ""},
		{"no_proxy case", []string{"HTTPS_PROXY", "http://p.example:1", "no_proxy", "G.Example"}, "https://g.EXAMPLE/", ""},
		{"no_proxy lists", []string{"HTTPS_PROXY", "http://p.example:1", "NO_PROXY", " a.example , g.example "}, "https://g.example/", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			proxy, err := proxyFunc(env(c.env...))
			if err != nil {
				t.Fatal(err)
			}
			u, _ := url.Parse(c.url)
			got, err := proxy(&http.Request{URL: u})
			if err != nil {
				t.Fatal(err)
			}
			var s string
			if got != nil {
				s = got.String()
			}
			if s != c.want {
				t.Errorf("proxy = %q, want %q", s, c.want)
			}
		})
	}
}

// A malformed proxy names its variable and why, never its value.
func TestProxyFunc_refusals(t *testing.T) {
	const secret = "proxy-pw-5e9"
	cases := []struct{ key, value, reason string }{
		{"https_proxy", "p.example:3128", "no_scheme"},
		{"HTTP_PROXY", "ftp://p.example", "unsupported_scheme"},
		{"https_proxy", "http://", "no_host"},
		{"https_proxy", "http://user:" + secret + "@p.example:99999", "bad_port"},
		{"https_proxy", "http://p.example:1/path", "has_path"},
		{"https_proxy", "http://p.example:1/?q=" + secret, "has_query"},
		{"https_proxy", "http://p.example:1/#" + secret, "has_fragment"},
		{"https_proxy", "http://bad_host-.example:1", "bad_host"},
		{"https_proxy", "http://10.0.0.256:1", "bad_host"},
		{"https_proxy", "socks5://:" + secret + "@p.example:1", "bad_userinfo"},
		{"no_proxy", "bücher.example", "non_ascii_host"},
		{"no_proxy", "\u212a.example", "non_ascii_host"},
		{"no_proxy", "*, bücher.example", "non_ascii_host"},
	}
	for _, c := range cases {
		t.Run(c.reason+" "+c.key, func(t *testing.T) {
			_, err := proxyFunc(env(c.key, c.value))
			if err == nil {
				t.Fatal("proxyFunc accepted it")
			}
			if want := "environment variable " + c.key + ": " + c.reason; err.Error() != want || strings.Contains(err.Error(), secret) {
				t.Errorf("err = %q, want %q", err, want)
			}
		})
	}
}
