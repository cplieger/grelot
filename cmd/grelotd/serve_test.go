//go:build linux

package main_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/wire"
)

// fails waits for a program that has to end by itself, and gives what it said.
func (r *running) fails(code int) string {
	r.t.Helper()
	select {
	case err := <-r.done:
		if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != code {
			r.t.Errorf("it ended with %v, want %d:\n%s", err, code, r.log)
		}
	case <-time.After(20 * time.Second):
		r.t.Errorf("it runs:\n%s", r.log)
	}
	return r.log.String()
}

func TestServe_refused(t *testing.T) {
	r := start(t, "")
	for name, b := range map[string]struct {
		stage string
		env   []string
		says  []string
	}{
		"a second server on one folder": {"state", []string{"DATA_DIR=" + r.dir}, []string{"another grelot server has this folder open"}},
		"no whole path":                 {"settings", []string{"DATA_DIR=not-to-be-shown"}, []string{"DATA_DIR has to be a whole path"}},
		"no whole path for its key":     {"settings", []string{"KEY_PATH=not-to-be-shown"}, []string{"KEY_PATH has to be a whole path"}},
		"one port for two":              {"ports", []string{"LISTEN_ADDR=:1", "PLAIN_LISTEN_ADDR=:1"}, []string{"PLAIN_LISTEN_ADDR", "LISTEN_ADDR"}},
		"one port for the other two":    {"ports", []string{"PLAIN_LISTEN_ADDR=:1", "OPS_LISTEN_ADDR=:1"}, []string{"PLAIN_LISTEN_ADDR", "OPS_LISTEN_ADDR"}},
		"a port that is taken":          {"ports", []string{"DATA_DIR=" + t.TempDir(), "LISTEN_ADDR=" + strings.TrimPrefix(r.url, "https://")}, []string{"LISTEN_ADDR", "port already in use"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			said := launch(t, append([]string{"DATA_DIR=" + filepath.Join(t.TempDir(), "data")}, b.env...)...).fails(1)
			for _, want := range append(b.says, `"msg":"app.start.failed","stage":"`+b.stage+`"`) {
				if !strings.Contains(said, want) {
					t.Errorf("it says\n%s\nwant %q in it", said, want)
				}
			}
			if strings.Contains(said, "to be shown") || strings.Contains(said, "to-be-shown") {
				t.Errorf("it shows what was set:\n%s", said)
			}
		})
	}
	r.register("ann") // the first one is not bothered
}

// Somebody stops a server that still waits for the one before it: that is no failure.
func TestServe_stoppedAtItsStart(t *testing.T) {
	t.Parallel()
	r := launch(t, "DATA_DIR="+start(t, "").dir)
	until(t, "it begins", func() bool { return strings.Contains(r.log.String(), `"lifecycle.app.started"`) })
	r.stop()
	if !strings.Contains(r.log.String(), `"level":"INFO","msg":"app.start.cancelled","stage":"state"`) {
		t.Errorf("it does not say that somebody has stopped it:\n%s", r.log)
	}
}

// "The server listens encrypted from its first start, and a key travels nowhere else."
func TestServe_doors(t *testing.T) {
	r := start(t, "")
	named := r.web.Clone()
	named.TLSClientConfig.ServerName = "grelot.internal"
	says := func(what string, web *http.Transport, url, method, host, key string, status int, code string) http.Header {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		c := http.Client{Transport: web, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status || code != "" && !strings.Contains(string(b), `"code":"`+code+`"`) || strings.Contains(string(b), theKey) {
			t.Errorf("%s: %d %s %v, want %d %s", what, resp.StatusCode, b, err, status, code)
		}
		if got := resp.Header.Get("Grelot-Build"); got != "v9.8.7-test" {
			t.Errorf("%s: the build is %q", what, got)
		}
		if encrypted := resp.TLS != nil; encrypted != strings.HasPrefix(resp.Header.Get("Strict-Transport-Security"), "max-age=31536000") {
			t.Errorf("%s: encrypted is %v, and it says %q", what, encrypted, resp.Header.Get("Strict-Transport-Security"))
		}
		return resp.Header
	}
	says("the version", r.web, r.url+"/api/version", "GET", "", "", 200, "")
	says("under its own name", named, r.url+"/api/version", "GET", "", "", 200, "")
	says("a name that is not its own", r.web, r.url+"/api/version", "GET", "grelot.example", "", 403, "host_not_allowed")
	if to := says("the plain door", r.web, r.plain+"/api/version?x=1", "GET", "", "", 308, "").Get("Location"); to != r.url+"/api/version?x=1" {
		t.Errorf("the plain door leads to %q", to)
	}
	says("a key at the plain door", r.web, r.plain+"/api/me", "GET", "", theKey, 403, "auth_https_required")
	says("something sent to the plain door", r.web, r.plain+"/api/register", "POST", "", "", 403, "auth_https_required")
	r.register("ann")
}

// "The server's version is the one that its image carries, else the one built in."
func TestServe_environment(t *testing.T) {
	dir, key := t.TempDir(), filepath.Join(t.TempDir(), "own", "a.key")
	r := start(t, dir, "BUILD_VERSION=v3.2.1", "KEY_PATH="+key, "LOG_FORMAT=made-up")
	got, err := r.on("one", "ann").send(t.Context(), "GET", "/api/version", nil)
	if err != nil || got.header.Get("Grelot-Build") != "v3.2.1" {
		t.Errorf("its build is %q, %v", got.header.Get("Grelot-Build"), err)
	}
	if first, rest, _ := strings.Cut(r.log.String(), "\n"); !strings.Contains(first, `"lifecycle.app.started"`) || !strings.Contains(rest, `"settings.value.refused","setting":"LOG_FORMAT"`) {
		t.Errorf("the log begins with\n%s\n%s", first, rest)
	}
	if _, err := os.Stat(key); err != nil {
		t.Errorf("its key is not where it should be: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "keys")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("there is a second key: %v", err)
	}
}

func TestServe_ops(t *testing.T) {
	r := start(t, "")
	get := func(path string) (int, string) {
		t.Helper()
		resp, err := http.Get(r.ops + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(b)
	}
	until(t, "the clockwork runs", func() bool { code, _ := get("/healthz"); return code == http.StatusOK })
	if code, _ := get("/readyz"); code != http.StatusOK {
		t.Errorf("/readyz answers %d", code)
	}
	ann, eve := r.register("ann"), r.register("eve")
	ann.post(wire.NewItem{To: wire.Names{"eve"}})
	<-eve.watch(t.Context(), long)
	_, page := get("/metrics")
	for _, want := range []string{
		`grelot_build_info{version="v9.8.7-test"} 1`, `grelot_http_requests_total{code="201",method="POST",refusal="",route="/api/items"} 1`, `grelot_http_request_duration_seconds_count{method="POST",route="/api/items"} 1`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("/metrics does not say %s", want)
		}
	}
	command := func(env string, args ...string) (int, string) {
		t.Helper()
		c := exec.Command(program, args...)
		c.Env = []string{atOnce, env, "DATA_DIR=" + t.TempDir()} // never the /data of whoever runs the test
		out, err := c.CombinedOutput()
		exit, failed := errors.AsType[*exec.ExitError](err)
		if err != nil && !failed {
			t.Fatal(err)
		}
		if failed {
			return exit.ExitCode(), string(out)
		}
		return 0, string(out)
	}
	at := "OPS_LISTEN_ADDR=" + strings.TrimPrefix(r.ops, "http://")
	if code, out := command(at, "health"); code != 0 {
		t.Errorf("health: %d %s", code, out)
	}
	if code, out := command(at, "version"); code != 0 || out != "v9.8.7-test\n" {
		t.Errorf("version: %d %q", code, out)
	}
	if code, out := command(at, "serve"); code != 64 || out != "grelotd: grelotd starts without a word: take `serve` out of `command:`\n" {
		t.Errorf("the old word: %d %q", code, out)
	}
	for _, args := range [][]string{{"help"}, {"help", "help"}, {"help", "health"}, {"help", "version"}, {"help", "reset"}, {"help", "store"}} {
		if code, out := command(at, args...); code != 0 || !strings.Contains(out, "grelotd ") || strings.Contains(out, "no command") {
			t.Errorf("%v: %d %q", args, code, out)
		}
	}
	if code, out := command(at, "help", "sing"); code != 2 || !strings.HasPrefix(out, "grelotd: there is no such command\nusage: ") || strings.Contains(out, "sing") {
		t.Errorf("help for what is not there: %d %q", code, out)
	}
	if code, out := command(at, "sing"); code != 2 || !strings.HasPrefix(out, "grelotd: there is no such command\nusage: ") || strings.Contains(out, "sing") {
		t.Errorf("an unknown command: %d %q", code, out)
	}
	r.stop()
	if code, out := command(at, "health"); code != 1 || out == "" {
		t.Errorf("health of a server that has stopped: %d %q", code, out)
	}
	if !strings.Contains(r.log.String(), `"msg":"app.stop.finished"`) {
		t.Errorf("it does not say that it has stopped:\n%s", r.log)
	}
}

// A server that takes some seconds for its answer is slow and not ill.
func TestHealth_slow(t *testing.T) {
	t.Parallel()
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { time.Sleep(5 * time.Second) }))
	defer slow.Close()
	c := exec.Command(program, "health")
	c.Env = []string{atOnce, "OPS_LISTEN_ADDR=" + slow.Listener.Addr().String()}
	if out, err := c.CombinedOutput(); err != nil {
		t.Errorf("%v: %s", err, out)
	}
}

// "The server makes a key file on its first start, beside the store and readable for itself
// alone, and never writes it anywhere else."
func TestServe_key(t *testing.T) {
	r := start(t, "")
	file := filepath.Join(r.dir, "keys", "grelot.key")
	made, err := os.ReadFile(file)
	if err != nil || len(made) == 0 {
		t.Fatalf("no key: %v", err)
	}
	for _, p := range []string{file, filepath.Dir(file)} {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is open to others: %v %v", p, info, err)
		}
	}
	r.stop()
	r = start(t, r.dir)
	r.stop()
	if now, err := os.ReadFile(file); err != nil || !bytes.Equal(now, made) {
		t.Errorf("the second start has another key (%v)", err)
	}
	secret := bytes.TrimSpace(made[bytes.LastIndexByte(bytes.TrimSpace(made), '\n')+1:])
	if err := filepath.WalkDir(r.dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || p == file {
			return err
		}
		b, err := os.ReadFile(p)
		if bytes.Contains(b, secret) {
			t.Errorf("the key stands in %s too", p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("no key"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = start(t, r.dir) // and the agents go on
	r.register("ann")
	r.unwell("key_file_unusable", "no key can be read from it")
	if !strings.Contains(r.log.String(), `"msg":"key.file.unusable"`) {
		t.Errorf("the log does not say why:\n%s", r.log)
	}
	r.stop()
	if now, err := os.ReadFile(file); err != nil || string(now) != "no key" {
		t.Errorf("it has written over the file: %q, %v", now, err)
	}
}

// "No text of a message, no title and no key ever stands in the log."
func TestLog(t *testing.T) {
	c := newCast(t)
	const text, title, word, name = "a-text-of-ann", "a-title-of-ann", "a-word-to-find", "nobody-of-that-name"
	i := c.ann.post(wire.NewItem{Path: "/workspace/x", Title: title, Text: text})
	c.ann.list("at", "/", "q", word)
	ask[wire.Posted](c.ann, "PUT", itemPath(i.Item.ID, ""), wire.ChangeItem{Text: new(wire.Text(text + " again"))}, ifMatch(i.Tag))
	c.eve.reads()
	c.ann.refused("no_agent", "POST", "/api/items", wire.NewItem{To: wire.Names{name}, Title: title, Text: text})
	c.ann.refused("bad_query", "GET", "/api/items?"+values(word, word), nil)
	c.ann.refused("invalid_body", "POST", "/api/items", []string{text})
	c.ann.refused("auth_key_invalid", "GET", "/api/me", nil, header{"Authorization", "Bearer " + word})
	c.stop()
	said := c.log.String()
	if !strings.Contains(said, `"path":"/api/items"`) {
		t.Fatalf("the log does not name the calls, so the test would see nothing:\n%s", said)
	}
	for _, secret := range []string{text, title, word, name, theKey} {
		if strings.Contains(said, secret) {
			t.Errorf("the log holds %q", secret)
		}
	}
}
