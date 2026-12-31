//go:build linux

package main_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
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
		env  []string
		says []string
	}{
		"a second server on one folder": {[]string{"DATA_DIR=" + r.dir}, []string{"another grelot server has this folder open"}},
		"no key":                        {[]string{"GRELOT_TOKEN="}, []string{"GRELOT_TOKEN"}},
		"a key that cannot be sent":     {[]string{"GRELOT_TOKEN=not to be shown"}, []string{"GRELOT_TOKEN holds a key that no program can send"}},
		"no whole path":                 {[]string{"DATA_DIR=not-to-be-shown"}, []string{"DATA_DIR has to be a whole path"}},
		"one port for both":             {[]string{"PLAIN_LISTEN_ADDR=:1", "OPS_LISTEN_ADDR=:1"}, []string{"PLAIN_LISTEN_ADDR", "OPS_LISTEN_ADDR"}},
		"a port that is taken":          {[]string{"DATA_DIR=" + t.TempDir(), "PLAIN_LISTEN_ADDR=" + strings.TrimPrefix(r.url, "http://")}, []string{"PLAIN_LISTEN_ADDR", "port already in use"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			said := launch(t, append([]string{"DATA_DIR=" + filepath.Join(t.TempDir(), "data")}, b.env...)...).fails(1)
			for _, want := range b.says {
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
		c.Env = []string{env, "DATA_DIR=" + t.TempDir()} // never the /data of whoever runs the test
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
	if code, out := command(at, "help", "sing"); code != 2 || !strings.HasPrefix(out, `grelotd: there is no command "help sing"`) {
		t.Errorf("help for what is not there: %d %q", code, out)
	}
	if code, out := command(at, "sing"); code != 2 || !strings.HasPrefix(out, `grelotd: there is no command "sing"`+"\nusage: ") {
		t.Errorf("an unknown command: %d %q", code, out)
	}
	r.stop()
	if code, out := command(at, "health"); code != 1 || out == "" {
		t.Errorf("health of a server that has stopped: %d %q", code, out)
	}
	if !strings.Contains(r.log.String(), `"msg":"server.stopped"`) {
		t.Errorf("it does not say that it has stopped:\n%s", r.log)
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
	if said := launch(t, "DATA_DIR="+r.dir).fails(1); !strings.Contains(said, "the key in ") {
		t.Errorf("it says\n%s\nwant that the key cannot be used", said)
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
	c.ann.refused("key_refused", "GET", "/api/me", nil, header{"Authorization", "Bearer " + word})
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
