package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/update"
)

// versionServer answers GET /api/version with public, or a 404 when it
// is "", and GET /v1/version with v1; it records each request's path and
// Authorization.
func versionServer(t *testing.T, public, v1 string) (*testServer, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var asked []string
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		v := v1
		if r.URL.Path == "/api/version" {
			v = public
		}
		if v == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Grelot-Version", v)
		_, _ = w.Write([]byte(`{"version":"` + v + `"}`))
	}))
	t.Cleanup(hs.Close)
	return &testServer{URL: hs.URL}, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), asked...)
	}
}

// grelot update --check reads the server's public version, falls back to
// GET /v1/version with the token on a server before the route, and says
// what an update would do without changing anything.
func TestUpdate_check(t *testing.T) {
	const due = "this client is v1.2.0 and the server v1.3.0: run grelot update to install v1.3.0\n"
	for _, tc := range []struct {
		name, client, public, v1 string
		args                     []string
		code                     int
		out, errOut              string
		asked                    []string
	}{
		{"an update is due", "v1.2.0", "v1.3.0", "", []string{"--check"}, 0, due, "", []string{"/api/version "}},
		{"current", "v1.3.0", "v1.3.0", "", nil, 0, "grelot v1.3.0 is the server's version: nothing to update\n", "", []string{"/api/version "}},
		{"a server before the route", "v1.2.0", "", "v1.3.0", []string{"--check"}, 0, due, "", []string{"/api/version ", "/v1/version Bearer test-token"}},
		{"an older server", "v1.4.0", "v1.3.0", "", nil, 1, "", "older than this client's v1.4.0: run grelot update --downgrade", []string{"/api/version "}},
		{"an older server, checked with --downgrade", "v1.4.0", "v1.3.0", "", []string{"--check", "--downgrade"}, 0, "this client is v1.4.0 and the server v1.3.0: run grelot update --downgrade to install v1.3.0\n", "", []string{"/api/version "}},
		{"a promoted stable image of this release", "v1.3.0", "v1.3.0-dev.9", "", nil, 0, "grelot v1.3.0 is the release of the server's v1.3.0-dev.9: nothing to update\n", "", []string{"/api/version "}},
		{"the release of this dev build", "v1.3.0-dev.9", "v1.3.0", "", []string{"--check"}, 0, "this client is v1.3.0-dev.9 and the server v1.3.0: run grelot update to install v1.3.0\n", "", []string{"/api/version "}},
		{"a server built from source", "v1.2.0", "dev", "", []string{"--downgrade"}, 1, "", "not a release tag", []string{"/api/version "}},
		{"an argument", "v1.2.0", "v1.3.0", "", []string{"now"}, 2, "", "grelot update takes no arguments", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts, asked := versionServer(t, tc.public, tc.v1)
			a := newAgent(t, ts, "s-1", "")
			a.env.Version = tc.client
			code, out, errOut := a.run(append([]string{"update"}, tc.args...)...)
			if code != tc.code || out != tc.out || !strings.Contains(errOut, tc.errOut) || (tc.errOut == "") != (errOut == "") {
				t.Errorf("exit %d, stdout %q, stderr %q; want %d, %q and %q", code, out, errOut, tc.code, tc.out, tc.errOut)
			}
			if got := asked(); strings.Join(got, ",") != strings.Join(tc.asked, ",") {
				t.Errorf("asked %q, want %q", got, tc.asked)
			}
		})
	}
}

// The public route needs only the config's server: a config whose token
// does not load still finds the server's version.
func TestUpdate_checkNeedsNoToken(t *testing.T) {
	ts, _ := versionServer(t, "v1.3.0", "")
	a := newAgent(t, ts, "s-1", "")
	writeClientConfig(t, a.env.ConfigDir, "server: "+ts.URL+"\n")
	a.env.Version = "v1.3.0"
	if code, out, errOut := a.run("update", "--check"); code != 0 || out != "grelot v1.3.0 is the server's version: nothing to update\n" {
		t.Errorf("exit %d, stdout %q, stderr %q; want 0 and the current line", code, out, errOut)
	}
}

// A server's version that is not a tag is refused without its text: the
// server wrote it, and it may hold terminal controls.
func TestUpdate_refusesAVersionWithoutItsText(t *testing.T) {
	ts, _ := versionServer(t, `v1.3.0\u001b]0;forged\u0007`, "")
	a := newAgent(t, ts, "s-1", "")
	code, out, errOut := a.run("update", "--check")
	if code != 1 || out != "" || !strings.Contains(errOut, "not a release tag") || strings.ContainsAny(errOut, "\x1b\a") || strings.Contains(errOut, "forged") {
		t.Errorf("exit %d, stdout %q, stderr %q; want 1 and a refusal naming no part of the version", code, out, errOut)
	}
}

// The fallback to GET /v1/version, on a 404 or a 429 from the public
// route, takes the version from its answer or from the 426 refusing this
// client; any other answer is named by its status alone, none of its text
// printed.
func TestUpdate_fallbackReadsOnlyAnAnswerOrA426(t *testing.T) {
	const due = "this client is v1.1.0 and the server v1.3.0: run grelot update to install v1.3.0\n"
	for _, tc := range []struct {
		name                 string
		public, status, code int
		stdout, stderr       string
	}{
		{"a 426", http.StatusNotFound, http.StatusUpgradeRequired, 0, due, ""},
		{"a spent public limit, then an answer", http.StatusTooManyRequests, http.StatusOK, 0, due, ""},
		{"a 400", http.StatusNotFound, http.StatusBadRequest, 1, "", "grelot: the server answered 400 to GET /v1/version, so grelot update cannot tell its version\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/version" {
					w.WriteHeader(tc.public)
					return
				}
				w.Header().Set("Grelot-Version", "v1.3.0")
				w.Header().Set("Grelot-Status", "grelot: forged status")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"error":"forged refusal","code":"refused"}`))
			}))
			t.Cleanup(hs.Close)
			a := newAgent(t, &testServer{URL: hs.URL}, "s-1", "")
			if code, out, errOut := a.run("update", "--check"); code != tc.code || out != tc.stdout || errOut != tc.stderr {
				t.Errorf("exit %d, stdout %q, stderr %q; want %d, %q and %q", code, out, errOut, tc.code, tc.stdout, tc.stderr)
			}
		})
	}
}

// A hook file that ran while it was current is marked, so a client whose
// provider file asks for a newer one prints its note on update and right
// after grelot version's client line, with or without a loadable token,
// and only for the detected host.
func TestUpdate_printsTheNoteOfAHookFileThatRan(t *testing.T) {
	ts, _ := versionServer(t, "v1.3.0", "")
	a := hooked(t, newAgent(t, ts, "s-1", ""), "alpha", hookTurnFile)
	a.env.Version = "v1.3.0"
	in, _ := json.Marshal(map[string]string{"session_id": "s-1", "prompt": "go on"})
	a.env.Stdin = strings.NewReader(string(in))
	if code, _, errOut := a.run("hook", "alpha", "prompt"); code != 0 {
		t.Fatalf("hook exit %d, stderr %q", code, errOut)
	}
	a.env.Providers = providerSet(t, "alpha", strings.Replace(hookTurnFile, "hooks:\n", "hooks:\n  version: 1\n", 1), "beta", betaFile)
	const note = "grelot: the alpha hook file on this machine is version 0 and its provider file asks for version 1; ask the user to update the hook file as the provider's setup page shows (docs/hosts/alpha.md in the grelot repository for a provider grelot ships)\n"
	const current = "grelot v1.3.0 is the server's version: nothing to update\n"
	a.env.Build = "v1.3.0"
	check := func(label string) {
		t.Helper()
		if code, out, _ := a.run("update", "--check"); code != 0 || out != current+note {
			t.Errorf("%s: update exit %d, stdout %q; want 0 and %q", label, code, out, current+note)
		}
		if code, out, _ := a.run("version"); code != 0 || !strings.HasPrefix(out, "grelot client v1.3.0\n"+note+"grelot server ") {
			t.Errorf("%s: grelot version exit %d, stdout %q; want 0 and the note right after the client line", label, code, out)
		}
	}
	check("with the token")
	a.vars[client.EnvTokenFile] = filepath.Join(t.TempDir(), "absent")
	check("with a token file that does not load")
	delete(a.vars, client.EnvTokenFile)
	delete(a.vars, "ALPHA_ID")
	if code, out, _ := a.run("update", "--check"); code != 0 || strings.Contains(out, "hook file") {
		t.Errorf("with no host detected: exit %d, stdout %q; want 0 and no note", code, out)
	}
}

// fail prints each error as one safe line, whatever text it quotes: a
// usage error, any other error, and each of a joinedError's by its own
// rule.
func TestFail_printsSafeLines(t *testing.T) {
	const quoted = "a path \x1b]0;forged\x07\nand more\u202e"
	for _, tc := range []struct {
		name   string
		err    error
		code   int
		stderr string
	}{
		{"an error", errors.New(quoted), exitFailed, "grelot: a path  ]0;forged  and more \n"},
		{"a usage error", usagef("", "%s", quoted), exitUsage, "grelot: a path  ]0;forged  and more \n"},
		{"joined errors", joinedError{usagef("", "first"), errors.New("second\nline")}, exitUsage, "grelot: first\ngrelot: second line\n"},
		{"an empty join", joinedError{}, exitFailed, "grelot: \n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var errOut strings.Builder
			r := &run{Env: &Env{Stderr: &errOut}}
			if code := r.fail(tc.err); code != tc.code || errOut.String() != tc.stderr {
				t.Errorf("exit %d, stderr %q; want %d and %q", code, errOut.String(), tc.code, tc.stderr)
			}
		})
	}
}

// fakeClientEnv makes the test binary act as an installed client:
// TestFakeInstalledClient prints the variable's value as its report.
const fakeClientEnv = "GRELOT_CLI_FAKE_CLIENT"

func TestFakeInstalledClient(t *testing.T) {
	report := os.Getenv(fakeClientEnv)
	if report == "" {
		t.Skip("run only as the fake installed client")
	}
	fmt.Print(report)
	os.Exit(0)
}

// After an install, update runs the new client's grelot version with this
// command's --provider and relays only its local lines, the hook-file
// notes, never its server line or what follows; a report that does not
// confirm the version says so.
func TestUpdate_installRelaysOnlyTheNewClientsLocalLines(t *testing.T) {
	const asset = "grelot-linux-amd64"
	s := sha256.Sum256([]byte("new"))
	files := map[string]string{asset: "new", asset + ".sha256": hex.EncodeToString(s[:]) + "  " + asset + "\n"}
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[strings.TrimPrefix(r.URL.Path, "/rel/v1.3.0/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(hs.Close)
	plan, err := update.Decide("v1.2.0", "v1.3.0", false)
	if err != nil {
		t.Fatal(err)
	}
	const installed = "grelot v1.3.0 is installed in place of v1.2.0"
	for _, tc := range []struct {
		name, flag, report, want string
		argv                     []string
	}{
		{"with --provider", "alpha", "grelot client v1.3.0\ngrelot: a note\ngrelot server v1.3.0\x1b]0;forged\x07\ngrelot: a skew line\n", installed + "\ngrelot: a note\n", []string{"--provider", "alpha", "version"}},
		{"another version reported", "", "grelot client v1.2.0\ngrelot server v1.3.0\n", installed + ", but its grelot version did not confirm it: check both with grelot version\n", []string{"version"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(fakeClientEnv, tc.report)
			exe := filepath.Join(t.TempDir(), "grelot")
			if err := os.WriteFile(exe, []byte("old"), 0o750); err != nil {
				t.Fatal(err)
			}
			var argv []string
			var out strings.Builder
			u := &update.Updater{
				Transport: hs.Client().Transport, Release: hs.URL + "/rel/",
				LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
				Command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
					if name != exe {
						t.Errorf("ran %s, want the installed %s", name, exe)
					}
					argv = args
					return exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFakeInstalledClient$")
				},
				Out: &out, Exe: exe, GOOS: "linux", GOARCH: "amd64", PID: 42,
				Rename: os.Rename, Now: time.Now,
			}
			r := &run{Env: &Env{Stdout: &out}, providerFlag: tc.flag}
			if err := r.installWith(t.Context(), plan, u); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(argv, tc.argv) || out.String() != tc.want {
				t.Errorf("argv %q, stdout %q; want %q and %q", argv, out.String(), tc.argv, tc.want)
			}
		})
	}
}
