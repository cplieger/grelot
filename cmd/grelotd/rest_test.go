//go:build linux

package main_test

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/wire"
)

// What the table of the calls refuses for all of them.
func TestCalls_refusedByTheTable(t *testing.T) {
	c := newCast(t)
	c.ann.refused("idempotency_key_unsupported", "GET", "/api/me", nil, header{"Idempotency-Key", `"0123456789abcdef0123456789abcdef"`})
	if r := c.ann.refused("wire_mismatch", "POST", "/api/me/change", wire.ChangeMe{Description: "x"}, header{"Wire-Version", "9.0"}); r.status != http.StatusConflict {
		t.Errorf("another version: %+v", r)
	}
	if r := c.ann.refused("body_too_large", "POST", "/api/me/change", wire.ChangeMe{Description: wire.Line(strings.Repeat("a", 2<<20))}); r.status != http.StatusRequestEntityTooLarge {
		t.Errorf("too long: %+v", r)
	}
}

// The same key at the same moment, also from many: the item is there once.
func TestPost_key_Concurrent(t *testing.T) {
	c := newCast(t)
	var all sync.WaitGroup
	places := make([]string, 8)
	for i := range places {
		all.Go(func() {
			for range 50 {
				got, err := c.ann.send(t.Context(), "POST", "/api/items", wire.NewItem{Path: "/x", Title: "once"}, header{"Idempotency-Key", `"0123456789abcdef0123456789abcdef"`})
				if err != nil {
					t.Error(err)
					return
				}
				if places[i] = got.header.Get("Location"); places[i] != "" {
					return
				}
				time.Sleep(20 * time.Millisecond) // another one is at it
			}
		})
	}
	all.Wait()
	if n := c.ann.list("at", "/x").Total; n != 1 || places[0] == "" || slices.ContainsFunc(places, func(p string) bool { return p != places[0] }) {
		t.Errorf("%d are there, at %q, want one", n, places)
	}
}

// Where an agent runs on its machine and which session it is are for the server alone.
func TestWho_saysNoMore(t *testing.T) {
	r := start(t, "")
	eve := r.on("one", "sentinel-session")
	ask[wire.Me](eve, "POST", "/api/register", wire.Register{Name: "eve", Description: "works", Environment: "sentinel-environment", Paths: wire.Places{{Path: "/workspace/x", Copy: "sentinel-copy"}}})
	joe := r.register("joe", "/workspace/x")
	id := eve.post(wire.NewItem{Path: "/workspace/x", Title: "t", Text: "@joe"}).Item.ID
	for _, call := range []string{"/api/agents", "/api/me", "/api/inbox", itemPath(id, ""), "/api/items?at=/"} {
		got, err := joe.send(t.Context(), "GET", call, nil)
		if err != nil || got.status != http.StatusOK || strings.Contains(string(got.body), "sentinel") {
			t.Errorf("%s: %v\n%s", call, err, got.body)
		}
	}
	r.stop()
	if strings.Contains(r.log.String(), "sentinel") {
		t.Errorf("the log says\n%s", r.log)
	}
}

// "`/readyz` goes red first": while the server lets the open calls go it takes no new ones.
func TestServe_stopping(t *testing.T) {
	c := newCast(t)
	ready := func() int {
		resp, err := http.Get(c.ops + "/readyz")
		if err != nil {
			return 0
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := ready(); got != http.StatusOK {
		t.Fatalf("a server that runs says %d", got)
	}
	end := c.eve.watch(t.Context(), long)
	until(t, "eve can be woken", func() bool { return c.ann.watched("eve") })
	// a call whose body is still on its way keeps the server up while it stops
	slow, err := tls.Dial("tcp", strings.TrimPrefix(c.url, "https://"), &tls.Config{RootCAs: c.web.TLSClientConfig.RootCAs})
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Close()
	fmt.Fprintf(slow, "POST /api/me/change HTTP/1.1\r\nHost: localhost\r\nAuthorization: Bearer %s\r\n%s: one\r\n%s: claude:ann\r\nContent-Type: application/json\r\nContent-Length: 20\r\nExpect: 100-continue\r\n\r\n", theKey, wire.HeaderMachine, wire.HeaderSession)
	if line, err := bufio.NewReader(slow).ReadString('\n'); err != nil || !strings.Contains(line, "100 Continue") { // it reads the body now
		t.Fatalf("%q %v", line, err)
	}
	stopped := make(chan struct{})
	go func() { defer close(stopped); c.stop() }()
	c.eve.ends(end, "stopping")
	if got := ready(); got != http.StatusServiceUnavailable {
		t.Errorf("the open calls are let go, and /readyz says %d", got)
	}
	slow.Close()
	<-stopped
	if strings.Contains(c.log.String(), `"level":"ERROR"`) {
		t.Errorf("a stop with a call open is an error:\n%s", c.log)
	}
}
