package client

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
)

// "The program sends its key over http only to an address at home": the ones that the server takes it from.
func TestHome(t *testing.T) {
	t.Parallel()
	for ip, want := range map[string]bool{
		"127.0.0.1": true, "::1": true, "192.168.1.20": true, "10.1.2.3": true, "172.16.0.1": true, "172.32.0.1": false, "::ffff:192.168.1.20": true, "fd00::1": true,
		"203.0.113.9": false, "2001:db8::1": false, "100.64.0.1": false, "169.254.1.1": false, "fe80::1": false, "0.0.0.0": false,
	} {
		if got := home(netip.MustParseAddr(ip)); got != want {
			t.Errorf("home(%s) = %v", ip, got)
		}
	}
}

// Nothing goes out to an address that is not at home, and no proxy ever sees the key.
func TestNewAPI_keyWithoutEncryption(t *testing.T) {
	t.Parallel()
	var got, proxied atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { got.Add(1); _, _ = w.Write([]byte("{}")) }))
	defer srv.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { proxied.Add(1) }))
	defer proxy.Close()
	through := func(name string) (string, bool) { return proxy.URL, name == "HTTP_PROXY" }
	call := func(server string) error {
		a, err := NewAPI(&Config{Server: server, Key: "sentinel"}, through)
		if err != nil {
			t.Fatal(err)
		}
		a.Once = true
		_, err = a.Do(t.Context(), &Call{Method: http.MethodGet, Path: "/api/me"}, nil)
		return err
	}
	if err := call(srv.URL); got.Load() != 1 {
		t.Errorf("at home it answers %v after %d calls", err, got.Load())
	}
	if err := call("http://203.0.113.9:29252"); err == nil || !strings.Contains(err.Error(), "not in your home network") {
		t.Errorf("elsewhere it answers %v", err)
	}
	if proxied.Load() != 0 {
		t.Error("a proxy has seen the key")
	}
}
