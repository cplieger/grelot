package cli

import (
	"strings"
	"testing"
)

// secretOut runs each surface that prints a config error, the CLI's stderr,
// version's stdout and a hook's notice, and fails when any carries leak.
func secretOut(t *testing.T, a *agent, leak string) {
	t.Helper()
	a = hooked(t, a, "alpha", hookTurnFile)
	_, out, errOut := a.run("me")
	if strings.Contains(out+errOut, leak) {
		t.Errorf("grelot me printed the secret: stdout %d bytes, stderr %d bytes", len(out), len(errOut))
	}
	if _, out, errOut = a.run("version"); strings.Contains(out+errOut, leak) {
		t.Errorf("grelot version printed the secret: stdout %d bytes, stderr %d bytes", len(out), len(errOut))
	}
	for _, role := range []string{"session_start", "prompt", "stop"} {
		if _, out, errOut = a.hook(role, `{"session_id":"s-1","prompt":"x"}`); strings.Contains(out+errOut, leak) {
			t.Errorf("hook %s printed the secret: stdout %d bytes, stderr %d bytes", role, len(out), len(errOut))
		}
	}
}

func TestOutput_neverCarriesTheTokenFileValue(t *testing.T) {
	const bearer = "sentinel-bearer-7f3a"
	t.Run("the token set as the path", func(t *testing.T) {
		a := newAgent(t, &testServer{URL: "http://127.0.0.1:1"}, "s-1", "")
		a.vars["GRELOT_TOKEN_FILE"] = bearer
		secretOut(t, a, bearer)
	})
	t.Run("a missing mount", func(t *testing.T) {
		a := newAgent(t, &testServer{URL: "http://127.0.0.1:1"}, "s-1", "")
		mount := "/run/secrets/" + bearer
		a.vars["GRELOT_TOKEN_FILE"] = mount
		secretOut(t, a, mount)
	})
}
