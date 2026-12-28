//go:build linux

package main_test

import (
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// broken is a proxy in front of a server. The server has the first new item or change, and its answer
// never comes: instead answers. then runs in between. A server that is gone is a 502.
func broken(t *testing.T, s *server, then func(), instead http.HandlerFunc) (addr string, sent *atomic.Int32) {
	t.Helper()
	to, err := url.Parse("http://" + s.addr)
	if err != nil {
		t.Fatal(err)
	}
	quiet := log.New(io.Discard, "", 0)
	proxy, sent := httputil.NewSingleHostReverseProxy(to), &atomic.Int32{}
	proxy.ErrorLog = quiet
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	front := &http.Server{ErrorLog: quiet, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut && (r.Method != http.MethodPost || r.URL.Path != "/api/items") || sent.Add(1) > 1 {
			proxy.ServeHTTP(w, r)
			return
		}
		out := r.Clone(r.Context())
		out.URL.Scheme, out.URL.Host, out.RequestURI = to.Scheme, to.Host, ""
		resp, err := http.DefaultTransport.RoundTrip(out)
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode >= http.StatusMultipleChoices {
			t.Errorf("the first one was answered %d", resp.StatusCode)
		}
		then()
		instead(w, r)
	})}
	go func() { _ = front.Serve(ln) }()
	t.Cleanup(func() { front.Close() })
	return "http://" + ln.Addr().String(), sent
}

// "A save whose answer never came is sent again by itself with the same key. If that fails
// too, the program names the command that shows what one has posted."
func TestPost_noAnswer(t *testing.T) {
	t.Parallel()
	line := func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
	page := func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "<html>bad gateway</html>", http.StatusBadGateway)
	}
	inJSON := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	for name, c := range map[string]struct {
		instead  http.HandlerFunc
		restarts bool
	}{
		"a proxy answers in JSON": {inJSON(502, `{"code":"bad_gateway"}`), false}, "a proxy says that all is well": {inJSON(200, `{}`), false},
		"the line breaks": {line, false}, "the line breaks, and the server starts again": {line, true},
		"a proxy answers": {page, false}, "a proxy answers, and the server starts again": {page, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := start(t, "", "")
			ann := s.on("", "s-ann").register("ann")
			s.on("", "s-eve").register("eve")
			addr, sent := broken(t, s, func() {
				if c.restarts {
					s.stop(syscall.SIGKILL)
					start(t, s.dir, s.addr)
				}
			}, c.instead)
			ann.settings(map[string]any{"server": addr, "token": theKey, "machine": ann.machine()})
			id := ann.post("@eve", "said once", "text")
			if sent.Load() != 2 {
				t.Errorf("it was sent %d times, want twice", sent.Load())
			}
			ann.ok("", "show", "mine").says("1 written by @ann", id+" @ann")
		})
	}
	for name, c := range map[string]struct {
		instead http.HandlerFunc
		args    []string
		look    string
	}{
		"nobody answers a post any more":  {line, []string{"post", "/workspace/x", "said once", "--desc", "no change"}, "`grelot show mine`"},
		"nobody answers a reply any more": {page, []string{"reply", "1"}, "`grelot show mine`"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := start(t, "", "")
			ann := s.on("", "s-ann").register("ann")
			ann.post("/workspace/x", "there", "text")
			addr, _ := broken(t, s, func() { s.stop(syscall.SIGKILL) }, c.instead)
			ann.settings(map[string]any{"server": addr, "token": theKey, "machine": ann.machine()})
			ann.run("text", c.args...).ends(1).
				says("something in front of it answered 502", "Nobody knows whether it was saved: "+c.look, "Send it again only if it is not there")
		})
	}
}

// "A save under If-Match whose answer was lost is sent again by itself and lands once."
func TestChange_noAnswer(t *testing.T) {
	t.Parallel()
	line := func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
	for name, restarts := range map[string]bool{"the line breaks": false, "the line breaks, and the server starts again": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := start(t, "", "")
			ann, eve := s.on("", "s-ann").register("ann"), s.on("", "s-eve").register("eve")
			id := ann.post("@eve", "said", "the old text")
			eve.ok("", "inbox")
			addr, sent := broken(t, s, func() {
				if restarts {
					s.stop(syscall.SIGKILL)
					start(t, s.dir, s.addr)
				}
			}, line)
			ann.settings(map[string]any{"server": addr, "token": theKey, "machine": ann.machine()})
			ann.ok("the new text", "change", id).says("Changed "+id, "was saved already").silent("Nobody is woken")
			if sent.Load() != 2 {
				t.Errorf("it was sent %d times, want twice", sent.Load())
			}
			eve.ok("", "inbox").says("the new text")
			eve.ok("", "inbox").says("nothing new")

			if restarts {
				return
			}
			sent.Store(1) // the proxy lets all through
			plan, dir := ann.doc("/workspace/x", "a plan", "one\n"), t.TempDir()
			file := ann.ok("", "show", plan, "--to", dir).id(`Written: (\S+)`)
			for _, line := range []string{"two\n", "three\n"} { // each save leaves the line that the next one needs
				write(t, file, folder(t, dir)[filepath.Base(file)]+line)
				sent.Store(0)
				ann.ok("", "change", plan, "--file", file).says("Changed "+plan, "was saved already")
			}
			eve.ok("", "show", plan).says("| one\n", "| two\n", "| three\n")
		})
	}
}

// A text of the greatest size, at 4 KB a second.
func TestPost_slowLine(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	ann := s.on("", "s-ann").register("ann")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			from, err := ln.Accept()
			if err != nil {
				return
			}
			to, err := net.Dial("tcp", s.addr)
			if err != nil {
				from.Close()
				continue
			}
			go func() { _, _ = io.Copy(from, to); from.Close() }()
			go func() {
				for err == nil {
					if _, err = io.CopyN(to, from, 400); err == nil {
						time.Sleep(100 * time.Millisecond)
					}
				}
				to.Close()
			}()
		}
	}()
	ann.settings(map[string]any{"server": "http://" + ln.Addr().String(), "token": theKey, "machine": ann.machine()})
	id := ann.post("/workspace/x", "long", strings.Repeat("1234567\n", 64<<10/8))
	ann.ok("", "show", "mine").says("1 written by @ann", id+" @ann")
}

// The program knows an answer of the server by its version.
func TestServer_everyAnswerHasTheVersion(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	for _, c := range [][3]string{
		{"GET", "/api/me", ""},
		{"GET", "/api/version", ""},
		{"GET", "/api/nothing", ""},
		{"GET", "/nothing", ""},
		{"GET", "/", ""},
		{"PUT", "/api/me", ""},
		{"GET", "/api//me", ""},
		{"POST", "/api/register", "{"},
		{"POST", "/api/items", strings.Repeat("a", 3<<20)},
	} {
		req, err := http.NewRequestWithContext(t.Context(), c[0], "http://"+s.addr+c[1], strings.NewReader(c[2]))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+theKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Errorf("%s %s: %v", c[0], c[1], err)
			continue
		}
		resp.Body.Close()
		if resp.Header.Get("Wire-Version") == "" {
			t.Errorf("%s %s answers %d without a version", c[0], c[1], resp.StatusCode)
		}
	}
}
