package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const target = "v1.3.0"

// plan is the install Decide answers for a client behind target.
var plan, _ = Decide("v1.2.0", target, false)

// fakeGoEnv makes the test binary act as go: TestFakeGo prints a module
// proxy's words on both streams, then fails when the variable is "fail",
// or writes the client go install would build into GOBIN, its body naming
// the package and the GOFLAGS, GOPROXY and GOARCH it was run with.
const fakeGoEnv = "GRELOT_UPDATE_FAKE_GO"

func TestFakeGo(t *testing.T) {
	mode := os.Getenv(fakeGoEnv)
	if mode == "" {
		t.Skip("run only as the fake go")
	}
	fmt.Println("grelot: proxy text on stdout")
	fmt.Fprintln(os.Stderr, "go: proxy text on stderr")
	if mode == "fail" {
		os.Exit(1)
	}
	args := os.Args[len(os.Args)-2:]
	name := "grelot"
	if os.Getenv("GOOS") == "windows" {
		name += ".exe"
	}
	built := "built " + strings.Join(args, " ") + " GOFLAGS=" + os.Getenv("GOFLAGS") + " GOPROXY=" + os.Getenv("GOPROXY") + " GOARCH=" + os.Getenv("GOARCH")
	if err := os.WriteFile(filepath.Join(os.Getenv("GOBIN"), name), []byte(built), 0o755); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

// fakeGrelotEnv makes the test binary act as the installed client's
// grelot version: TestFakeGrelot prints the value of the variable, or
// fails when it is "fail".
const fakeGrelotEnv = "GRELOT_UPDATE_FAKE_GRELOT"

func TestFakeGrelot(t *testing.T) {
	mode := os.Getenv(fakeGrelotEnv)
	switch mode {
	case "":
		t.Skip("run only as the fake installed client")
	case "fail":
		os.Exit(2)
	}
	fmt.Print(mode)
	os.Exit(0)
}

// fakeCommand runs the test binary in place of a program: as the new client for its grelot
// version, and as go for goArgs. It fails t for anything else.
func fakeCommand(t *testing.T, staged string, goArgs ...string) func(ctx context.Context, name string, args ...string) *exec.Cmd {
	t.Helper()
	return func(ctx context.Context, name string, args ...string) *exec.Cmd {
		test := "TestFakeGo"
		switch {
		case name == staged && slices.Equal(args, []string{"version"}):
			test = "TestFakeGrelot"
		case len(goArgs) == 0 || name != "/opt/go/bin/go" || !slices.Equal(args, goArgs):
			t.Errorf("ran %s %q", name, args)
		}
		return exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^" + test + "$", "--"}, args...)...)
	}
}

// u42 is where an update of process 42 puts the new program before it takes the place of exe.
func u42(exe string) string {
	return filepath.Join(filepath.Dir(exe), ".update-42-"+filepath.Base(exe))
}

// release serves files under /rel/<target>/: name to body, a missing
// name answering 404.
func release(t *testing.T, files map[string]string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[strings.TrimPrefix(r.URL.Path, "/rel/"+target+"/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ts.Close)
	return ts
}

func sum(body, name string) string {
	s := sha256.Sum256([]byte(body))
	return hex.EncodeToString(s[:]) + "  " + name + "\n"
}

// newUpdater is an Updater over a temp binary "old" and ts, with no go on
// PATH unless a test sets LookPath.
func newUpdater(t *testing.T, ts *httptest.Server, goos string) (*Updater, *bytes.Buffer) {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "grelot")
	if err := os.WriteFile(exe, []byte("old"), 0o750); err != nil {
		t.Fatal(err)
	}
	t.Setenv(fakeGrelotEnv, "grelot client "+target+"\n")
	was := movePause
	movePause = 0
	t.Cleanup(func() { movePause = was })
	out := &bytes.Buffer{}
	return &Updater{
		Transport: ts.Client().Transport, Release: ts.URL + "/rel/",
		LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
		Command:  fakeCommand(t, u42(exe)), Out: out,
		Exe: exe, GOOS: goos, GOARCH: "amd64", PID: 42,
		Rename: os.Rename, Now: time.Now,
	}, out
}

// body reads path, failing the test when it is absent.
func body(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// noStaged fails when anything but the binary is left beside it.
func noStaged(t *testing.T, u *Updater) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(u.Exe))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("files beside the binary: %v, want only it", entries)
	}
}

// unchanged fails unless the binary is still "old" with nothing beside it.
func unchanged(t *testing.T, u *Updater) {
	t.Helper()
	if got := body(t, u.Exe); got != "old" {
		t.Errorf("binary %q, want it unchanged", got)
	}
	noStaged(t, u)
}

func TestInstallFromTheRelease(t *testing.T) {
	ts := release(t, map[string]string{"grelot-linux-amd64": "new", "grelot-linux-amd64.sha256": sum("new", "grelot-linux-amd64")})
	u, _ := newUpdater(t, ts, "linux")
	if _, err := u.Install(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	if got := body(t, u.Exe); got != "new" {
		t.Errorf("binary %q, want the release's", got)
	}
	noStaged(t, u)
}

func TestInstallRefusesABadDownload(t *testing.T) {
	name := "grelot-linux-amd64"
	for test, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"a checksum of other bytes":          {map[string]string{name: "new", name + ".sha256": sum("other", name)}, "does not match its checksum file"},
		"a checksum file naming another":     {map[string]string{name: "new", name + ".sha256": sum("new", "grelot-darwin-arm64")}, "is not one line"},
		"a checksum file of two lines":       {map[string]string{name: "new", name + ".sha256": sum("new", name) + sum("new", name)}, "is not one line"},
		"a checksum file in upper case":      {map[string]string{name: "new", name + ".sha256": strings.ToUpper(sum("new", name)[:64]) + "  " + name + "\n"}, "is not one line"},
		"a checksum file over its 1 KiB cap": {map[string]string{name: "new", name + ".sha256": sum("new", name) + strings.Repeat(" ", maxSum)}, "is over 1024 bytes"},
	} {
		t.Run(test, func(t *testing.T) {
			u, _ := newUpdater(t, release(t, tc.files), "linux")
			if _, err := u.Install(t.Context(), plan); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want a refusal naming %q", err, tc.want)
			}
			unchanged(t, u)
		})
	}
}

// A binary over its cap, or one cut short of its Content-Length, is
// refused and leaves nothing.
func TestInstallRefusesABadBinary(t *testing.T) {
	name := "grelot-linux-amd64"
	for test, tc := range map[string]struct {
		serve func(w http.ResponseWriter)
		want  string
	}{
		"a Content-Length over the cap": {func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", strconv.Itoa(maxBinary+1))
		}, "is over 67108864 bytes"},
		"a body over the cap": {func(w http.ResponseWriter) {
			w.(http.Flusher).Flush()
			_, _ = w.Write(make([]byte, maxBinary+1))
		}, "is over 67108864 bytes"},
		"a body cut short": {func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", "10")
			_, _ = w.Write([]byte("new"))
		}, "could not download " + "%s: the connection closed before an answer"},
	} {
		t.Run(test, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, ".sha256") {
					_, _ = w.Write([]byte(sum("new", name)))
					return
				}
				tc.serve(w)
			}))
			t.Cleanup(ts.Close)
			u, _ := newUpdater(t, ts, "linux")
			want := strings.Replace(tc.want, "%s", u.Release+target+"/"+name, 1)
			if _, err := u.Install(t.Context(), plan); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("error %v, want %q", err, want)
			}
			unchanged(t, u)
		})
	}
}

// With no binary for this system, update builds the server's version with
// go install when go is on PATH, and otherwise names the line to run.
func TestInstallWithNoReleaseBinary(t *testing.T) {
	for _, files := range []map[string]string{
		{},
		{"grelot-linux-amd64.sha256": sum("new", "grelot-linux-amd64")},
	} {
		t.Run(fmt.Sprintf("%d files", len(files)), func(t *testing.T) {
			ts := release(t, files)
			pkg := "github.com/cplieger/grelot/cmd/grelot@" + target
			t.Run("go on PATH", func(t *testing.T) {
				t.Setenv(fakeGoEnv, "1")
				t.Setenv("GOFLAGS", "-mod=mod")
				t.Setenv("GOPROXY", "https://proxy.example")
				t.Setenv("GOARCH", "arm64")
				u, out := newUpdater(t, ts, "linux")
				u.LookPath = func(string) (string, error) { return "/opt/go/bin/go", nil }
				u.Command = fakeCommand(t, u42(u.Exe), "install", pkg)
				if _, err := u.Install(t.Context(), plan); err != nil {
					t.Fatalf("%v; output %s", err, out)
				}
				if got := body(t, u.Exe); got != "built install "+pkg+" GOFLAGS=-mod=mod GOPROXY=https://proxy.example GOARCH=arm64" {
					t.Errorf("binary %q, want go install's of the server's version with the user's GOFLAGS, GOPROXY and GOARCH, not the running client's amd64", got)
				}
				if want := "grelot " + target + " has no client binary for linux/amd64; building it with go install " + pkg + "\n"; out.String() != want {
					t.Errorf("output %q, want only %q: go's own words never print", out, want)
				}
				noStaged(t, u)
			})
			t.Run("go fails", func(t *testing.T) {
				t.Setenv(fakeGoEnv, "fail")
				u, out := newUpdater(t, ts, "linux")
				u.LookPath = func(string) (string, error) { return "/opt/go/bin/go", nil }
				u.Command = fakeCommand(t, u42(u.Exe), "install", pkg)
				_, err := u.Install(t.Context(), plan)
				if err == nil || err.Error() != "go install "+pkg+" failed (exit status 1); nothing was changed: run go install "+pkg+" yourself to see why" || strings.Contains(out.String(), "proxy text") {
					t.Errorf("error %v, output %q; want the fixed refusal and none of go's words", err, out)
				}
				unchanged(t, u)
			})
			t.Run("no go", func(t *testing.T) {
				u, _ := newUpdater(t, ts, "linux")
				_, err := u.Install(t.Context(), plan)
				if err == nil || !strings.HasSuffix(err.Error(), "go is not on PATH; with Go installed, run: go install github.com/cplieger/grelot/cmd/grelot@"+target) {
					t.Errorf("error %v, want it to end with the go install line", err)
				}
				unchanged(t, u)
			})
		})
	}
}

// "It tries the new program before it throws the old one away": one that does not start never
// takes the place of the old one. What it says of its own comes back, made safe, up to its
// line about the server.
func TestInstall_triesTheNewOne(t *testing.T) {
	ts := release(t, map[string]string{"grelot-linux-amd64": "new", "grelot-linux-amd64.sha256": sum("new", "grelot-linux-amd64")})
	for name, tc := range map[string]struct {
		prints string
		want   []string
		runs   bool
	}{
		"the target":                    {"grelot client v1.3.0\nnote \x1b[2J\nsecond note\ngrelot server v1.3.0\ngrelot: more\n", []string{"note  [2J", "second note"}, true},
		"the target alone":              {"grelot client v1.3.0\n", nil, true},
		"it talks without an end":       {"grelot client v1.3.0\n" + strings.Repeat("x", 2*maxReport) + "\n", nil, true},
		"notes that were cut off":       {"grelot client v1.3.0\na note\n", nil, true},
		"another version":               {"grelot client v1.2.0\ngrelot server v1.3.0\n", nil, false},
		"a program that does not start": {"fail", nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			u, _ := newUpdater(t, ts, "linux")
			t.Setenv(fakeGrelotEnv, tc.prints)
			says, err := u.Install(t.Context(), plan)
			if tc.runs {
				if err != nil || !slices.Equal(says, tc.want) || body(t, u.Exe) != "new" {
					t.Errorf("Install() = %q, %v, and the binary is %q; want %q", says, err, body(t, u.Exe), tc.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "does not run on this machine") || !strings.Contains(err.Error(), "the old one stays") {
				t.Errorf("Install() = %v, want that the old one stays", err)
			}
			unchanged(t, u)
		})
	}
}

// "After an update the check runs with the tool that was chosen."
func TestInstall_withTheTool(t *testing.T) {
	ts := release(t, map[string]string{"grelot-linux-amd64": "new", "grelot-linux-amd64.sha256": sum("new", "grelot-linux-amd64")})
	u, _ := newUpdater(t, ts, "linux")
	var ran []string
	u.Provider, u.Command = "alpha", func(ctx context.Context, _ string, args ...string) *exec.Cmd {
		ran = args
		return exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFakeGrelot$")
	}
	if _, err := u.Install(t.Context(), plan); err != nil || !slices.Equal(ran, []string{"--provider", "alpha", "version"}) {
		t.Errorf("it ran %q, %v", ran, err)
	}
}

// A plan Decide did not make installs nothing.
func TestInstallRefusesAPlanThatInstallsNothing(t *testing.T) {
	u, _ := newUpdater(t, release(t, nil), "linux")
	same, _ := Decide(target, target, false)
	for _, p := range []Plan{{target: target}, same} {
		if _, err := u.Install(t.Context(), p); err == nil || err.Error() != "there is nothing to install" {
			t.Errorf("Install(%+v) = %v, want a refusal", p, err)
		}
	}
	unchanged(t, u)
}

func TestDecide(t *testing.T) {
	for _, tc := range []struct {
		current, target string
		downgrade       bool
		want            string // "install", "none", else in the refusal
	}{
		{"v1.2.0", "v1.3.0", false, "install"},
		{"v1.3.0-dev.4", "v1.3.0", false, "install"},
		{"v1.3.0-dev.4", "v1.3.0-dev.5", false, "install"},
		{"v1.3.0", "v1.3.0", false, "none"},
		{"v1.3.0", "v1.3.0", true, "none"},
		{"v1.3.0", "v1.3.0-dev.9", false, "none"},
		{"v1.3.0", "v1.3.0-dev.9", true, "none"},
		{"v1.3.0-dev.9", "v1.3.0-dev.4", false, "--downgrade"},
		{"v1.3.0", "v1.2.9", false, "--downgrade"},
		{"v1.3.0", "v1.2.9", true, "install"},
		{"dev", "v1.3.0", false, "cannot order"},
		{"dev", "v1.3.0", true, "install"},
		{"v1.2.0", "dev", true, "not a release tag"},
		{"v1.2.0", "v1.3.1-0.20261201120000-abcdef123456", true, "not a release tag"},
		{"v1.2.0", "v1.3.0+dirty", true, "not a release tag"},
	} {
		t.Run(tc.current+" to "+tc.target+" "+strconv.FormatBool(tc.downgrade), func(t *testing.T) {
			p, err := Decide(tc.current, tc.target, tc.downgrade)
			var want Plan
			switch tc.want {
			case "install":
				want = Plan{target: tc.target, install: true}
			case "none":
				want = Plan{target: tc.target}
			default:
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("%+v, %v; want a refusal naming %q", p, err, tc.want)
				}
				return
			}
			if err != nil || p != want {
				t.Errorf("%+v, %v; want %+v", p, err, want)
			}
		})
	}
	// A version that is not a tag is refused without its text.
	if _, err := Decide("v1.2.0", "v1.3.0\x1b]0;forged\x07", false); err == nil || strings.ContainsAny(err.Error(), "\x1b\x07") || strings.Contains(err.Error(), "forged") {
		t.Errorf("error %v, want a refusal naming no part of the version", err)
	}
}

func TestDiscover(t *testing.T) {
	for name, tc := range map[string]struct {
		answer http.HandlerFunc
		want   string // the version, or what stands in the error
	}{
		"the version": {func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"api":"1.0","app":"` + target + `"}`))
		}, target},
		"a server without it": {http.NotFound, "answered 404"},
		"a redirect, never followed": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		}, "answered 302"},
		"no version": {func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) }, "does not say which version"},
	} {
		t.Run(name, func(t *testing.T) {
			var asked atomic.Value
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked.Store(r.URL.Path + " " + r.Header.Get("Authorization"))
				tc.answer(w, r)
			}))
			t.Cleanup(ts.Close)
			server, err := Discover(t.Context(), ts.Client().Transport, ts.URL+"/prefix")
			got := server.App
			if err != nil {
				got = err.Error()
			}
			if !strings.Contains(got, tc.want) || (err == nil) != (tc.want == target) {
				t.Errorf("Discover() = %q, %v, want %q", got, err, tc.want)
			}
			if asked.Load() != "/prefix/api/version " {
				t.Errorf("it asked for %q, want /prefix/api/version without a key", asked.Load())
			}
		})
	}
}

// A failure no answer ended is named by its class: the names a
// certificate holds, which a server chooses, never reach the terminal.
func TestDiscoverNamesAFailureByItsClass(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"app":"` + target + `"}`))
	}))
	t.Cleanup(ts.Close)
	rt := ts.Client().Transport.(*http.Transport).Clone()
	rt.TLSClientConfig.ServerName = "grelot.test"
	_, err := Discover(t.Context(), rt, ts.URL)
	if want := "the server " + ts.URL + " cannot be reached: its certificate does not hold for this name. On the server, `docker exec grelot /grelotd admin set-address https://<name>:29250` adds one. If it knew this name before, look first whether the server can read its accounts: without them it knows no name"; err == nil || err.Error() != want {
		t.Errorf("error %v, want %s", err, want)
	}
}

func TestCheckRedirect(t *testing.T) {
	for to, ok := range map[string]bool{
		"https://objects.githubusercontent.com/a/b":                                      true,
		"https://Release-Assets.githubusercontent.com/a":                                 true,
		"https://github.com/cplieger/grelot/releases/download/v1.2.9/grelot-linux-amd64": false,
		"https://github.com/cplieger/grelot/releases/download/v1.3.0/grelot-linux-arm64": false,
		"http://objects.githubusercontent.com/a":                                         false,
		"https://user@objects.githubusercontent.com/a":                                   false,
		"https://evil.example/objects.githubusercontent.com":                             false,
	} {
		req := httptest.NewRequest(http.MethodGet, to, http.NoBody)
		if err := checkRedirect(req, make([]*http.Request, 1)); (err == nil) != ok {
			t.Errorf("redirect to %s: %v, want allowed %t", to, err, ok)
		}
	}
	// via holds the requests before this one: 5 for the fifth redirect.
	req := httptest.NewRequest(http.MethodGet, "https://objects.githubusercontent.com/a", http.NoBody)
	if err := checkRedirect(req, make([]*http.Request, 5)); err != nil {
		t.Errorf("redirect 5 refused: %v, want it followed", err)
	}
	if err := checkRedirect(req, make([]*http.Request, 6)); err == nil {
		t.Errorf("redirect 6 allowed, want at most 5")
	}
}

// A refused redirect names nothing of the URL the answering host wrote.
func TestInstallRefusesARedirectWithoutItsURL(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example/%E2%80%AEforged?sig=secret", http.StatusFound)
	}))
	t.Cleanup(ts.Close)
	u, _ := newUpdater(t, ts, "linux")
	_, err := u.Install(t.Context(), plan)
	if err == nil || err.Error() != "the download was redirected off GitHub's release hosts; nothing was changed" {
		t.Errorf("error %v, want the refusal alone", err)
	}
	unchanged(t, u)
}

// On Windows the binary moves aside, the new one moves in, and a failure
// puts the old one back or names the file to restore.
func TestReplaceAside(t *testing.T) {
	ts := release(t, map[string]string{"grelot-windows-amd64.exe": "new", "grelot-windows-amd64.exe.sha256": sum("new", "grelot-windows-amd64.exe")})
	t.Run("moved in, with the earlier asides removed", func(t *testing.T) {
		u, _ := newUpdater(t, ts, "windows")
		dir := filepath.Dir(u.Exe)
		for _, name := range []string{"grelot.old-7-123", "grelot.old-x-1", "other.old-7-123"} {
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Mkdir(filepath.Join(dir, "grelot.old-8-123"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := u.Install(t.Context(), plan); err != nil {
			t.Fatal(err)
		}
		entries, _ := os.ReadDir(dir)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if got := body(t, u.Exe); got != "new" || len(names) != 5 || !strings.HasPrefix(names[1], "grelot.old-42-") ||
			names[2] != "grelot.old-8-123" || names[3] != "grelot.old-x-1" || names[4] != "other.old-7-123" {
			t.Errorf("binary %q, folder %q; want the new binary, this update's aside, the folder and the two unmatched names", got, names)
		}
	})
	// The first step moves the binary aside, the second the new one in, and the third puts the
	// old one back.
	for test, failing := range map[string][]int{"the new one does not move in": {2}, "nor the old one back": {2, 3}} {
		t.Run(test, func(t *testing.T) {
			u, _ := newUpdater(t, ts, "windows")
			u.Rename = func(from, to string) error {
				step := 1
				if to == u.Exe {
					step = map[bool]int{true: 2, false: 3}[from == u42(u.Exe)]
				}
				if slices.Contains(failing, step) {
					return errors.New("denied")
				}
				return os.Rename(from, to)
			}
			_, err := u.Install(t.Context(), plan)
			if len(failing) == 2 {
				entries, _ := os.ReadDir(filepath.Dir(u.Exe))
				if len(entries) != 1 {
					t.Fatalf("folder %v, want the aside file alone", entries)
				}
				aside := filepath.Join(filepath.Dir(u.Exe), entries[0].Name())
				want := "restore it with Move-Item -LiteralPath " + psQuote(aside) + " -Destination " + psQuote(u.Exe)
				if err == nil || !strings.HasSuffix(err.Error(), want) || body(t, aside) != "old" {
					t.Errorf("error %v; want it to end with %q and the old binary in the aside file", err, want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "the old one is back") || body(t, u.Exe) != "old" {
				t.Errorf("error %v; want the old binary back", err)
			}
			noStaged(t, u)
		})
	}
	t.Run("a scanner holds the new one for a while", func(t *testing.T) {
		u, _ := newUpdater(t, ts, "windows")
		held := 0
		u.Rename = func(from, to string) error {
			if to == u.Exe && held < moveTries-1 {
				held++
				return errors.New("the file is in use")
			}
			return os.Rename(from, to)
		}
		if _, err := u.Install(t.Context(), plan); err != nil || body(t, u.Exe) != "new" {
			t.Errorf("after %d tries: %v, and the binary is %q", held, err, body(t, u.Exe))
		}
	})
	t.Run("another update holds the lock", func(t *testing.T) {
		u, _ := newUpdater(t, ts, "windows")
		lock := filepath.Join(filepath.Dir(u.Exe), ".grelot.update.lock")
		if err := os.WriteFile(lock, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := u.Install(t.Context(), plan); err == nil || body(t, u.Exe) != "old" {
			t.Errorf("error %v; want a refusal and the binary unchanged", err)
		}
		old := time.Now().Add(-staleLock - time.Minute)
		if err := os.Chtimes(lock, old, old); err != nil {
			t.Fatal(err)
		}
		if _, err := u.Install(t.Context(), plan); err != nil || body(t, u.Exe) != "new" {
			t.Errorf("error %v; want a stale lock taken over", err)
		}
	})
	t.Run("a lock that cannot be written names no other update", func(t *testing.T) {
		u, _ := newUpdater(t, ts, "windows")
		_, err := u.lock(filepath.Join(t.TempDir(), "absent", ".grelot.update.lock"))
		if err == nil || !strings.Contains(err.Error(), "could not take its lock") || strings.Contains(err.Error(), "another grelot update") {
			t.Errorf("error %v, want the lock's own failure", err)
		}
	})
}

func TestPSQuote(t *testing.T) {
	if got := psQuote("C:\\Users\\O'Neil\u2019s\\grelot.exe"); got != "'C:\\Users\\O''Neil\u2019\u2019s\\grelot.exe'" {
		t.Errorf("psQuote = %s, want each single-quote character doubled inside one literal", got)
	}
}
