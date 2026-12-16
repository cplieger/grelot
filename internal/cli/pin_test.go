package cli

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/grelot/v2/internal/client"
)

// A command whose pinned certificate ends within 30 days warns once on
// stderr, naming its subject and end date, before what the command itself
// prints; a hook, whose streams are its provider's, prints no warning. The
// malformed proxy stops both right after the config loads, before anything
// is sent.
func TestRun_warnsOfAPinnedCertificateEnding(t *testing.T) {
	var n atomic.Int64
	srv := newTestServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { n.Add(1) }))
	t.Cleanup(srv.Close)
	end := srv.Certificate().NotAfter
	a := newAgent(t, &testServer{URL: srv.URL}, "s-1", "")
	a.vars["https_proxy"] = "http://proxy.example:99999"
	a.env.Now = func() time.Time { return end.Add(-10 * 24 * time.Hour) }
	_, _, stderr := a.run("me")
	want := `grelot: the pinned certificate "O=Acme Co" ends on ` + end.UTC().Format(time.DateOnly) + " UTC: copy the server's tls-public/bundle.pem into pin: again when it stages its next root, and once more after the rotation completes\n" +
		"grelot: environment variable https_proxy: bad_port\n"
	if stderr != want {
		t.Errorf("stderr %q, want %q", stderr, want)
	}
	a.env.Now = func() time.Time { return end.Add(-31 * 24 * time.Hour) }
	if _, _, stderr := a.run("me"); strings.Contains(stderr, "pinned certificate") {
		t.Errorf("31 days ahead: stderr %q, want no warning", stderr)
	}
	a.env.Now = func() time.Time { return end.Add(-10 * 24 * time.Hour) }
	hooked(t, a)
	a.env.Stdin = strings.NewReader(`{"agent_id":"s-1"}`)
	if _, stdout, stderr := a.run("hook", "alpha", "session_start"); strings.Contains(stdout+stderr, "pinned certificate") {
		t.Errorf("a hook printed the warning: stdout %q, stderr %q", stdout, stderr)
	}
	if got := n.Load(); got != 0 {
		t.Errorf("the server took %d requests, want none", got)
	}
}

// A hook that cannot reach the server for a failed certificate check says
// so, with the reason class, in the line its provider prints.
func TestFailLine_namesTheCertificateReason(t *testing.T) {
	err := &client.UnreachableError{Addr: "g.example:7443", Cert: "its certificate has expired or is not valid yet"}
	if got := failLine(err, 0); !strings.Contains(got, "the server failed its certificate check: its certificate has expired or is not valid yet") || strings.Contains(got, "g.example") {
		t.Errorf("failLine = %q, want the certificate reason and not the server's host", got)
	}
}

// A fault with no reason of its own sends the agent to grelot me and
// quotes none of the error's text, wrapped or not.
func TestFailLine_quotesNoErrorText(t *testing.T) {
	for _, err := range []error{
		errors.New("client config /home/u/.config/grelot/config.yaml: sentinel-Q7"),
		fmt.Errorf("grelot: %w", errors.New("the server https://g.example/sentinel-Q7 refused")),
	} {
		if got := failLine(err, 0); got != "grelot: could not check this session's identity (run grelot me for the reason); nothing is held\n" {
			t.Errorf("failLine(%q) = %q, want the grelot me reason only", err, got)
		}
	}
}
