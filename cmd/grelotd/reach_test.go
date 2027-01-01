//go:build linux

package main_test

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	"github.com/cplieger/grelot/internal/wire"
)

// The monitoring asks by a name once the person has saved it, at once and after a start too, and no key of a machine saves one. The
// server never takes away the way that the person came by.
func TestReach(t *testing.T) {
	r := start(t, "")
	const path = "/api/signin/reach"
	asks := func(r *running) int {
		t.Helper()
		q, err := http.NewRequestWithContext(t.Context(), http.MethodGet, r.ops+"/metrics", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		q.Host = "grelot"
		resp, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if is := r.register("ann").wrong(); len(is) > 0 {
		t.Errorf("a home that calls it by its number has done nothing wrong, and the list says %v", is)
	}
	if got := asks(r); got/100 != 4 {
		t.Errorf("by a name that nobody gave it, it answers %d", got)
	}
	var stored struct {
		Tag string `json:"tag"`
	}
	read := func() string {
		t.Helper()
		if err := json.Unmarshal(r.asPerson("GET", path, nil).body, &stored); err != nil {
			t.Fatal(err)
		}
		return stored.Tag
	}
	value := func(proxy, name string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"value":{"trusted_proxies":[%s],"certificate_path":"","key_path":"","monitoring_names":[%s]}}`, proxy, name))
	}
	if got, err := (agent{r: r}).send(t.Context(), "PUT", path, value("", `"grelot"`), ifMatch(read())); err != nil || got.status != http.StatusForbidden && got.status != http.StatusUnauthorized {
		t.Errorf("a key saves it: %d %s, %v", got.status, got.body, err)
	}
	if got := r.asPerson("PUT", path, value(`"127.0.0.1"`, ""), ifMatch(read())); got.status/100 != 4 || !strings.Contains(string(got.body), "reach_shuts_this_page") {
		t.Errorf("a proxy at the address of the person is answered %d %s", got.status, got.body)
	}
	if got := r.asPerson("PUT", path, value("", `"grelot"`), ifMatch(read())); got.status != http.StatusOK {
		t.Fatalf("the person saves it: %d %s", got.status, got.body)
	}
	if got := asks(r); got != http.StatusOK {
		t.Errorf("by its name it answers %d", got)
	}
	r.stop()
	if got := asks(start(t, r.dir)); got != http.StatusOK {
		t.Errorf("by its name it answers %d after a start", got)
	}
}

// "A person trusts a proxy, and who is the visitor": through it each visitor counts for themselves, so that whoever tries passwords
// holds up nobody else, and a sign-in works on the port without encryption, since the proxy says how the visitor came.
func TestReach_throughAProxy(t *testing.T) {
	r := start(t, nobody(t))
	b := r.browser()
	b.setUp("")
	_, got := b.call(http.MethodGet, "/api/signin/reach", nil)
	var stored struct {
		Tag string `json:"tag"`
	}
	if err := json.Unmarshal(got, &stored); err != nil {
		t.Fatal(err)
	}
	value := json.RawMessage(`{"value":{"trusted_proxies":["127.0.0.2"],"certificate_path":"","key_path":"","monitoring_names":[]}}`)
	if status, got := b.call(http.MethodPut, "/api/signin/reach", value, "If-Match", `"`+stored.Tag+`"`); status != http.StatusOK {
		t.Fatalf("the proxy is not saved: %d %s", status, got)
	}

	key := b.key("laptop")

	plain, err := url.Parse(r.plain)
	if err != nil {
		t.Fatal(err)
	}
	from := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 2)}}
	proxy := httptest.NewServer(&httputil.ReverseProxy{
		Transport: &http.Transport{DialContext: from.DialContext, DisableKeepAlives: true},
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(plain)
			p.Out.Header.Set("X-Forwarded-For", p.In.Header.Get("Visitor"))
			p.Out.Header.Set("X-Forwarded-Proto", "https")
			p.Out.Header.Del("Visitor")
		},
	})
	defer proxy.Close()
	b.url, b.client, b.who = proxy.URL, proxy.Client(), ""
	asks := func(visitor, user, password string) (s signIn) {
		t.Helper()
		_, got := b.call(http.MethodPost, "/api/auth/login/password", map[string]string{"username": user, "password": password}, "Visitor", visitor)
		if err := json.Unmarshal(got, &s); err != nil {
			t.Fatalf("%v in %s", err, got)
		}
		return s
	}
	const tries, another = "203.0.113.7", "203.0.113.8"
	for range 10 {
		asks(tries, "nobody@home.example", "sentinel, not mine")
	}
	if s := asks(tries, me, password); s.Code != "auth_rate_limited" && s.Code != "rate_limited" {
		t.Errorf("after ten wrong passwords of one visitor the next try is answered %+v", s)
	}
	first := asks(another, me, password)
	if first.Pending == nil {
		t.Fatalf("another visitor is held up: %+v", first)
	}
	_, got = b.call(http.MethodPost, "/api/auth/login/code", map[string]string{"ticket": first.Pending.Ticket, "code": b.code()}, "Visitor", another)
	var in signIn
	if err := json.Unmarshal(got, &in); err != nil || in.SignedIn == nil {
		t.Errorf("the sign-in through the proxy is answered %s, %v", got, err)
	}
	if !strings.Contains(r.log.String(), `"client_ip":"`+another+`"`) {
		t.Error("the log does not have the address of the visitor")
	}

	direct := r.web.Clone()
	direct.DialContext = from.DialContext
	b.client = &http.Client{Transport: direct}
	agent := []string{"Authorization", "Bearer " + key, "Grelot-Session", "claude:ann"}
	for _, at := range []string{r.plain, r.url} {
		b.url = at
		if status, got := b.call(http.MethodGet, "/api/agents", nil, agent...); !strings.Contains(string(got), "auth_https_required") {
			t.Errorf("a call of the proxy's own machine to %s, which does not say how it came, is answered %d %s", at, status, got)
		}
	}
}

// "For the day when nobody can open the app": one command on the server gives it its name and the proxy in front, without a sign-in. A wrong
// proxy, here the address that everybody comes from, shuts all of them out, and a second command lets them in again.
func TestReach_byCommand(t *testing.T) {
	t.Parallel()
	r := start(t, "")
	ann := r.register("ann")
	if said := done(t, r.dir, "admin", "set-address", "https://grelot.example.com", "--proxy", "127.0.0.1"); !strings.Contains(said, "127.0.0.1") {
		t.Errorf("it does not name the proxy: %s", said)
	}
	ask[wire.Me](ann, "GET", "/api/me", nil, header{"X-Forwarded-For", "203.0.113.9"}, header{"X-Forwarded-Proto", "https"})
	ann.refused("auth_https_required", "GET", "/api/me", nil)
	done(t, r.dir, "admin", "reset-reach")
	ask[wire.Me](ann, "GET", "/api/me", nil)
}
