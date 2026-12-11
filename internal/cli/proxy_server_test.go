//go:build !windows

package cli

import (
	"strings"
	"testing"
)

// TestRun_aMalformedProxyEndsTheCommand proves a proxy value httpclient
// refuses ends the command with envx's refusal, naming the variable and
// the rule, never the value, which can carry a password, and sends nothing.
func TestRun_aMalformedProxyEndsTheCommand(t *testing.T) {
	ts := newServer(t)
	a := newAgent(t, ts, "s-1", "")
	const password = "proxy-pass-91c"
	a.vars["https_proxy"] = "http://user:" + password + "@proxy.example:99999"
	code, out, errOut := a.run("me")
	if want := "grelot: environment variable https_proxy: bad_port\n"; code != 1 || errOut != want {
		t.Errorf("exit %d, stderr %q; want 1 and %q", code, errOut, want)
	}
	if printed := out + errOut; strings.Contains(printed, password) || strings.Contains(printed, "proxy.example") {
		t.Errorf("the command printed the value: stdout %q, stderr %q", out, errOut)
	}
	if n := len(ts.requests()); n != 0 {
		t.Errorf("the server saw %d requests, want none", n)
	}
}
