package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// secretOut runs each surface that prints a config error, the CLI's stderr,
// version's stdout and a hook's notice, and fails when any carries leak.
// With reached non-nil, me and each hook must also send a request the
// server counts in reached and print the redaction mark, so a config
// refusal that stops every request cannot pass the absence check unseen.
func secretOut(t *testing.T, a *agent, leak string, reached *atomic.Int64) {
	t.Helper()
	a = hooked(t, a, "alpha", hookTurnFile)
	sent := func(surface, out, errOut string, before int64) {
		t.Helper()
		if reached == nil {
			return
		}
		if reached.Load() == before {
			t.Errorf("%s sent no request to the server: stdout %d bytes, stderr %d bytes", surface, len(out), len(errOut))
		}
		if !strings.Contains(out+errOut, "[redacted]") {
			t.Errorf("%s printed no redaction mark: stdout %d bytes, stderr %d bytes", surface, len(out), len(errOut))
		}
	}
	before := load(reached)
	_, out, errOut := a.run("me")
	if strings.Contains(out+errOut, leak) {
		t.Errorf("grelot me printed the secret: stdout %d bytes, stderr %d bytes", len(out), len(errOut))
	}
	sent("grelot me", out, errOut, before)
	if _, out, errOut = a.run("version"); strings.Contains(out+errOut, leak) {
		t.Errorf("grelot version printed the secret: stdout %d bytes, stderr %d bytes", len(out), len(errOut))
	}
	for _, role := range []string{"session_start", "prompt", "stop"} {
		before = load(reached)
		a.env.Stdin = strings.NewReader(`{"session_id":"s-1","prompt":"x"}`)
		_, out, errOut = a.run("hook", "alpha", role)
		a.env.Stdin = strings.NewReader("")
		if strings.Contains(out+errOut, leak) {
			t.Errorf("hook %s printed the secret: stdout %d bytes, stderr %d bytes", role, len(out), len(errOut))
		}
		sent("hook "+role, out, errOut, before)
	}
}

// load reads n, or 0 when n is nil.
func load(n *atomic.Int64) int64 {
	if n == nil {
		return 0
	}
	return n.Load()
}

func TestOutput_neverCarriesTheTokenFileValue(t *testing.T) {
	const bearer = "sentinel-bearer-7f3a"
	t.Run("the token set as the path", func(t *testing.T) {
		a := newAgent(t, &testServer{URL: "http://127.0.0.1:1"}, "s-1", "")
		a.vars["GRELOT_TOKEN_FILE"] = bearer
		secretOut(t, a, bearer, nil)
	})
	t.Run("a missing mount", func(t *testing.T) {
		a := newAgent(t, &testServer{URL: "http://127.0.0.1:1"}, "s-1", "")
		mount := "/run/secrets/" + bearer
		a.vars["GRELOT_TOKEN_FILE"] = mount
		secretOut(t, a, mount, nil)
	})
}

func TestOutput_neverCarriesAReflectedBearer(t *testing.T) {
	const bearer = "sentinel-bearer-c2d9"
	for _, code := range []int{http.StatusUnauthorized, http.StatusInternalServerError} {
		var reached atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reached.Add(1)
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			w.Header().Set("Grelot-Status", "grelot: @a sent "+got)
			msg, _ := json.Marshal(map[string]string{"error": "refused " + got, "code": got})
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = w.Write(msg)
		}))
		t.Cleanup(srv.Close)
		// net/http trims the spaces and tabs around a header value, so the
		// padded file's bearer reaches the server, and its echo, bare.
		for _, content := range []string{bearer + "\n", bearer + " \t\n"} {
			reached.Store(0)
			a := newAgent(t, &testServer{URL: srv.URL}, "s-1", "")
			file := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			a.vars["GRELOT_TOKEN_FILE"] = file
			secretOut(t, a, bearer, &reached)
		}
	}
}
