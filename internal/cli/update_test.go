package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// floorInstall is the install line a floor server of v2.1.0 refuses with.
const floorInstall = "install grelot v2.1.0 with go install github.com/cplieger/grelot/v2@v2.1.0 or from https://github.com/cplieger/grelot/releases/tag/v2.1.0, then check both with grelot version"

// floorServer refuses every request naming a Grelot-Version, as a server
// whose floor is above every client the tests run, and answers GET
// /v1/version with serverVersion to a request naming none. It records the
// headers of each /v1/version request.
type floorServer struct {
	URL  string
	mu   sync.Mutex
	seen []http.Header
}

func newFloorServer(t *testing.T, serverVersion string) *floorServer {
	t.Helper()
	f := &floorServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/version" {
			f.mu.Lock()
			f.seen = append(f.seen, r.Header.Clone())
			f.mu.Unlock()
		}
		if r.Header.Get("Grelot-Version") != "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(envelope("upgrade_required", floorInstall)))
			return
		}
		if r.URL.Path != "/v1/version" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(envelope("not_found", "no such route")))
			return
		}
		_, _ = w.Write([]byte(`{"version":"` + serverVersion + `"}`))
	}))
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	return f
}

func (f *floorServer) versionReads() []http.Header {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen
}

// A client below the floor still gets the install line: grelot update reads
// the version as no one.
func TestUpdate_printsTheInstallLineBelowTheFloor(t *testing.T) {
	f := newFloorServer(t, "v2.1.0")
	a := newAgent(t, &testServer{URL: f.URL}, "s-1", "")
	code, out, errOut := a.run("update")
	if want := "grelot server v2.1.0\n" + floorInstall + "\n"; code != 0 || out != want {
		t.Fatalf("exit %d, stdout %q, want 0, %q; stderr %q", code, out, want, errOut)
	}
	seen := f.versionReads()
	if len(seen) != 1 {
		t.Fatalf("%d reads of /v1/version, want 1", len(seen))
	}
	for _, h := range []string{"Authorization", "Grelot-Version", "Grelot-Session", "Grelot-As", "Grelot-Self"} {
		if v, sent := seen[0][h]; sent {
			t.Errorf("grelot update sent %s %q, want none", h, v)
		}
	}
}

func TestUpdate_refusesAVersionThatIsNoRelease(t *testing.T) {
	for _, v := range []string{"v2.0.0/../../x", "latest", "dev", "v2.0.0-0.20261105101010-0123456789ab"} {
		t.Run(v, func(t *testing.T) {
			a := newAgent(t, &testServer{URL: newFloorServer(t, v).URL}, "s-1", "")
			code, out, errOut := a.run("update")
			if code != exitFailed || out != "" {
				t.Errorf("exit %d, stdout %q, want %d and nothing printed", code, out, exitFailed)
			}
			if !strings.Contains(errOut, "no grelot release") || strings.Contains(errOut, "go install") {
				t.Errorf("stderr %q, want the refusal naming no install line", errOut)
			}
		})
	}
}

func TestUpdate_takesNoArguments(t *testing.T) {
	a := newAgent(t, &testServer{URL: newFloorServer(t, "v2.1.0").URL}, "s-1", "")
	if code, _, errOut := a.run("update", "v2.1.0"); code != exitUsage || !strings.Contains(errOut, "takes no arguments") {
		t.Errorf("exit %d, stderr %q, want the usage refusal", code, errOut)
	}
}

// A refusal of a skew status from a newer server prints the skew line with
// the upgrade, after a command's refusal and after inbox's refused ack.
func TestSkewRefusal_printsTheUpgradeLine(t *testing.T) {
	const want = "grelot: if that refusal names something you did not send, this client may be out of date: this client is v1.1.0 and the server v2.1.0: " + floorInstall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Grelot-Version", "v2.1.0")
		if r.Method == http.MethodGet && r.URL.Path == "/v1/inbox" {
			_, _ = w.Write([]byte(`{"token":"t1","entries":[{"kind":"direct","from":"beta","text":"hi","seq":7,"message":7}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(envelope("not_found", "no such route")))
	}))
	t.Cleanup(srv.Close)
	for verb, after := range map[string]string{"me": "", "inbox": "grelot: the server refused this attempt"} {
		t.Run(verb, func(t *testing.T) {
			a := newAgent(t, &testServer{URL: srv.URL}, "s-1", "")
			code, _, errOut := a.run(verb)
			if code != exitFailed || !strings.Contains(errOut, want+"\n"+after) {
				t.Errorf("exit %d, stderr %q, want %d and the skew line %q followed by %q", code, errOut, exitFailed, want, after)
			}
		})
	}
}

// Every command class a client below the floor runs prints the floor line,
// which names grelot update and the server's install line, and no skew
// line beside it.
func TestBelowTheFloor_everyCommandClassPrintsTheFloorLine(t *testing.T) {
	const want = "grelot: this client is too old for this server: run grelot update, or " + floorInstall
	f := newFloorServer(t, "v2.1.0")
	check := func(t *testing.T, what, got string) {
		t.Helper()
		if !strings.Contains(got, want) {
			t.Errorf("%s %q, want the floor line %q", what, got, want)
		}
		if strings.Contains(got, "this client may be out of date") {
			t.Errorf("%s %q carries the skew line beside the floor line", what, got)
		}
	}
	t.Run("a command", func(t *testing.T) {
		a := newAgent(t, &testServer{URL: f.URL}, "s-1", "")
		code, _, errOut := a.run("me")
		if code != exitFailed {
			t.Errorf("exit %d, want %d", code, exitFailed)
		}
		check(t, "stderr", errOut)
	})
	t.Run("a hook", func(t *testing.T) {
		a := hooked(t, newAgent(t, &testServer{URL: f.URL}, "s-1", ""))
		code, out := a.hook("session_start", `{"session_id":"s-1"}`)
		if code != 0 {
			t.Errorf("exit %d, want 0", code)
		}
		check(t, "stdout", out)
	})
	t.Run("the watcher", func(t *testing.T) {
		a := newAgent(t, &testServer{URL: f.URL}, "s-1", "")
		a.env.Providers = providerSet(t, "alpha", alphaDoors)
		_, _, errOut := a.run("watch", "--door", "once")
		check(t, "stderr", errOut)
	})
}
