//go:build linux

package main_test

import (
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

// broken is a way to a server whose line breaks behind the first new item: the server has it,
// and its answer never comes. then runs in between.
func broken(t *testing.T, s *server, then func()) (addr string, sent *atomic.Int32) {
	t.Helper()
	to, err := url.Parse("http://" + s.addr)
	if err != nil {
		t.Fatal(err)
	}
	quiet := log.New(io.Discard, "", 0)
	proxy, sent := httputil.NewSingleHostReverseProxy(to), &atomic.Int32{}
	proxy.ErrorLog = quiet
	proxy.ErrorHandler = func(http.ResponseWriter, *http.Request, error) { panic(http.ErrAbortHandler) }
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	front := &http.Server{ErrorLog: quiet, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/items" || sent.Add(1) > 1 {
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
		if resp.StatusCode != http.StatusCreated {
			t.Errorf("the first one was answered %d", resp.StatusCode)
		}
		then()
		panic(http.ErrAbortHandler)
	})}
	go func() { _ = front.Serve(ln) }()
	t.Cleanup(func() { front.Close() })
	return "http://" + ln.Addr().String(), sent
}

// "A save whose answer never came is sent again by itself with the same key. If that fails
// too, the program names the command that shows what one has posted."
func TestPost_lineBroke(t *testing.T) {
	t.Parallel()
	for name, restarts := range map[string]bool{"and the server goes on": false, "and the server starts again": true} {
		t.Run(name, func(t *testing.T) {
			s := start(t, "", "")
			ann := s.on("", "s-ann").register("ann")
			s.on("", "s-eve").register("eve")
			addr, sent := broken(t, s, func() {
				if restarts {
					s.stop(syscall.SIGKILL)
					start(t, s.dir, s.addr)
				}
			})
			ann.settings(map[string]any{"server": addr, "token": theKey, "machine": machineOf(ann)})
			id := ann.post("@eve", "said once", "text")
			if sent.Load() != 2 {
				t.Errorf("it was sent %d times, want twice", sent.Load())
			}
			ann.ok("", "show", "mine").says("1 written by @ann", id+" @ann")
		})
	}
	t.Run("and nothing answers any more", func(t *testing.T) {
		s := start(t, "", "")
		ann := s.on("", "s-ann").register("ann")
		addr, sent := broken(t, s, func() { s.stop(syscall.SIGKILL) })
		ann.settings(map[string]any{"server": addr, "token": theKey, "machine": machineOf(ann)})
		ann.run("text", "post", "/workspace/x", "said once", "--desc", "no change").ends(1).
			says("cannot be reached", "Nobody knows whether it was saved: `grelot show mine`", "Send it again only if it is not there")
		if sent.Load() != 2 {
			t.Errorf("it was sent %d times, want twice", sent.Load())
		}
	})
}

func machineOf(a agent) string {
	_, rest, _ := strings.Cut(a.ok("", "who", "@ann", "--json").out, `"machine":"`)
	name, _, _ := strings.Cut(rest, `"`)
	return name
}
