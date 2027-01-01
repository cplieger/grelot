//go:build linux

package main_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/people/peopletest"
	"github.com/cplieger/grelot/internal/store"
)

// The two programs, built once: what an agent runs, and the server it talks to.
var program, serverProgram string

const theKey = "grelot_sentinel"

// atOnce has a program end without the second that the race detector gives it to find more.
const atOnce = "GORACE=atexit_sleep_ms=0"

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "grelot")
	if err != nil {
		panic(err)
	}
	program, serverProgram = filepath.Join(dir, "bin", "grelot"), filepath.Join(dir, "grelotd")
	for out, pkg := range map[string]string{program: ".", serverProgram: "../grelotd"} {
		// SQLite is C in the words of Go: to look at each of its pointers takes a sixth of the time of these tests
		build := exec.Command("go", "build", "-race", "-gcflags=modernc.org/...=-d=checkptr=0", "-ldflags", "-X main.version=v9.8.7 -X github.com/cplieger/grelot/internal/client.patience=8", "-o", out, pkg)
		if said, err := build.CombinedOutput(); err != nil {
			panic(fmt.Sprintf("build %s: %v\n%s", pkg, err, said))
		}
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// output is what a program writes, read while it runs.
type output struct {
	buf bytes.Buffer
	mu  sync.Mutex
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

// until waits for something to be true, and fails with what a program has written.
func until(t testing.TB, what string, o fmt.Stringer, is func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !is(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s does not happen:\n%s", what, o)
		}
	}
}

// server is a running grelotd.
type server struct {
	t    testing.TB
	cmd  *exec.Cmd
	log  *output
	done chan error
	web  *http.Transport // trusts it
	dir  string
	addr string
}

func (s *server) url() *url.URL { return &url.URL{Scheme: "https", Host: s.addr} }

// proxy hands calls on to it.
func (s *server) proxy() *httputil.ReverseProxy {
	p := httputil.NewSingleHostReverseProxy(s.url())
	p.Transport = s.web
	return p
}

// bundle holds the certificate that others trust it by.
func (s *server) bundle() string { return filepath.Join(s.dir, "tls-public", "bundle.pem") }

// start runs a server on a folder, a new one when it is empty, and at an address, any when
// that is empty.
func start(t testing.TB, dir, addr string) *server {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
		peopletest.Seed(t, dir, "v9.8.7")
	}
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	s := &server{t: t, dir: dir, log: &output{}, done: make(chan error, 1), cmd: exec.Command(serverProgram)}
	s.cmd.Env = []string{atOnce, "LISTEN_ADDR=" + addr, "PLAIN_LISTEN_ADDR=127.0.0.1:0", "OPS_LISTEN_ADDR=127.0.0.1:0", "DATA_DIR=" + dir}
	s.cmd.Stderr, s.cmd.Stdout = s.log, s.log
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { s.done <- s.cmd.Wait() }()
	t.Cleanup(func() { _ = s.cmd.Process.Kill() })
	started := regexp.MustCompile(`"msg":"httpserver.ports.opened","https":"([^"]+)"`)
	until(t, "the start of the server", s.log, func() bool {
		m := started.FindStringSubmatch(s.log.String())
		if m != nil {
			s.addr = m[1]
		}
		return m != nil
	})
	pem, err := os.ReadFile(s.bundle())
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(pem) {
		t.Fatalf("no certificate: %v", err)
	}
	s.web = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true}
	t.Cleanup(s.web.CloseIdleConnections)
	return s
}

var (
	keys    sync.Map                    // those that the machines of each server have
	cookies = map[string]*http.Cookie{} // that of the person, by the folder of the server
	atKeys  sync.Mutex                  // each key that is made changes the cookie
)

// key is that of a machine. The person makes it when it is first asked for.
func (s *server) key(machine string) string {
	s.t.Helper()
	of := s.dir + " " + machine
	if key, ok := keys.Load(of); ok {
		return key.(string)
	}
	atKeys.Lock()
	defer atKeys.Unlock()
	if key, ok := keys.Load(of); ok {
		return key.(string)
	}
	cookie := cookies[s.dir]
	if cookie == nil {
		cookie = peopletest.Cookie("now")
	}
	asPerson := func(method, path, body, account string) *http.Response {
		req, err := http.NewRequestWithContext(s.t.Context(), method, s.url().String()+path, strings.NewReader(body))
		if err != nil {
			s.t.Fatal(err)
		}
		req.AddCookie(cookie)
		for name, value := range map[string]string{"Sec-Fetch-Site": "same-origin", "Content-Type": "application/json", "Account-Expect": account} {
			if value != "" && (body != "" || name != "Content-Type") {
				req.Header.Set(name, value)
			}
		}
		resp, err := s.web.RoundTrip(req)
		if err != nil {
			s.t.Fatal(err)
		}
		return resp
	}
	is := asPerson(http.MethodGet, "/api/auth/me", "", "")
	is.Body.Close()
	resp := asPerson(http.MethodPost, "/api/auth/apikeys", fmt.Sprintf(`{"label":%q,"rights":["use"]}`, machine), is.Header.Get("Account-Hint"))
	defer resp.Body.Close()
	var made struct {
		Key string `json:"key"`
	}
	if b, err := io.ReadAll(resp.Body); err != nil || resp.StatusCode != http.StatusCreated || json.Unmarshal(b, &made) != nil || made.Key == "" {
		s.t.Fatalf("no key for %s: %d %s, %v", machine, resp.StatusCode, b, err)
	}
	for _, c := range resp.Cookies() {
		if c.Name == cookie.Name && c.Value != "" {
			cookies[s.dir] = &http.Cookie{Name: c.Name, Value: c.Value}
		}
	}
	keys.Store(of, made.Key)
	return made.Key
}

// later is the same server when all that was said and done is that much longer ago, as if it had run all the while.
func (s *server) later(d time.Duration) {
	s.t.Helper()
	s.stop(syscall.SIGTERM)
	ctx := s.t.Context()
	st, err := store.Open(ctx, peopletest.Config(s.dir, "v9.8.7"))
	if err != nil {
		s.t.Fatal(err)
	}
	err = st.DB().Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, `update items set created_at = created_at - ?1, said_at = said_at - ?1, opened_at = opened_at - ?1, ends_at = ends_at - ?1, over_at = over_at - ?1, finished_at = finished_at - ?1,
			rests_at = rests_at - ?1, closes_at = closes_at - ?1, closed_at = closed_at - ?1, saved_at = saved_at - ?1`, d.Milliseconds())
		if err == nil {
			_, err = tx.ExecContext(ctx, "update versions set saved_at = saved_at - ?1, aside_at = aside_at - ?1", d.Milliseconds())
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, "update clock set thinned_at = thinned_at - ?1, wiped_at = wiped_at - ?1, wiped_last_at = wiped_last_at - ?1", d.Milliseconds())
		}
		return err
	})
	if err = errors.Join(err, st.Close(ctx)); err != nil {
		s.t.Fatal(err)
	}
	*s = *start(s.t, s.dir, s.addr)
}

// stop ends it, at once or as it should end.
func (s *server) stop(how syscall.Signal) {
	s.t.Helper()
	if err := s.cmd.Process.Signal(how); err != nil {
		s.t.Fatal(err)
	}
	<-s.done
}

// agent is a session of a tool on a machine: its shell, its settings and its folder.
type agent struct {
	t      testing.TB
	env    map[string]string
	home   string
	dir    string
	as     string
	server string
	key    string // of its machine
	trust  string // the certificates that its machine trusts
	web    http.Client
}

// on is a session of Claude Code on a machine. All sessions of one machine share its home.
func (s *server) on(home, session string) agent {
	s.t.Helper()
	if home == "" {
		home = s.t.TempDir()
	}
	a := agent{t: s.t, home: home, dir: s.t.TempDir(), server: s.url().String(), web: http.Client{Transport: s.web}, env: map[string]string{"CLAUDE_CODE_SESSION_ID": session}, trust: s.bundle()}
	a.key = s.key(a.machine())
	a.settings(map[string]any{"server": a.server, "key": a.key})
	return a
}

// machine is what the settings call the machine that an agent is on.
func (a agent) machine() string { return filepath.Base(filepath.Dir(a.home)) + filepath.Base(a.home) }

func (a agent) settings(v any) {
	a.t.Helper()
	file := filepath.Join(a.home, ".config", "grelot", "config.json")
	b, err := json.Marshal(v)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(file), 0o700)
	}
	if err == nil {
		err = os.WriteFile(file+".new", b, 0o600)
	}
	if err == nil {
		err = os.Rename(file+".new", file) // another agent of the same home can read it at this moment
	}
	if err != nil {
		a.t.Fatal(err)
	}
}

// helper is the same session, spoken for by a helper.
func (a agent) helper(name string) agent { a.as = name; return a }

// in is the same session in another folder.
func (a agent) in(dir string) agent { a.dir = dir; return a }

// with is the same session with one more variable, or another value for one.
func (a agent) with(name, value string) agent {
	env := map[string]string{name: value}
	for k, v := range a.env {
		if k != name {
			env[k] = v
		}
	}
	a.env = env
	return a
}

// cmd is a command of the program in the agent's shell.
func (a agent) cmd(ctx context.Context, args ...string) *exec.Cmd {
	if a.as != "" {
		args = append([]string{"--as", a.as}, args...)
	}
	c := exec.CommandContext(ctx, program, args...)
	c.Dir = a.dir
	c.Env = []string{
		atOnce, "HOME=" + a.home, "PATH=" + filepath.Dir(program) + ":" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"SSL_CERT_FILE=" + a.trust,
	}
	for k, v := range a.env {
		c.Env = append(c.Env, k+"="+v)
	}
	return c
}

// result is what a command left: what it said, what it complained about, and its exit code.
type result struct {
	t    testing.TB
	what string
	out  string
	err  string
	code int
}

// run gives a command, with a text on its stdin.
func (a agent) run(stdin string, args ...string) result {
	a.t.Helper()
	c := a.cmd(a.t.Context(), args...)
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	return a.result(c, "grelot "+strings.Join(args, " "))
}

func (a agent) result(c *exec.Cmd, what string) result {
	a.t.Helper()
	var out, complained bytes.Buffer
	c.Stdout, c.Stderr = &out, &complained
	err := c.Run()
	if _, ended := errors.AsType[*exec.ExitError](err); err != nil && !ended {
		a.t.Fatal(err)
	}
	return result{t: a.t, what: what, out: out.String(), err: complained.String(), code: c.ProcessState.ExitCode()}
}

// shell gives a line that grelot has printed to bash, as an agent does.
func (a agent) shell(line string) result {
	a.t.Helper()
	c := a.cmd(a.t.Context())
	c.Path, c.Args = "/bin/bash", []string{"bash", "-c", line}
	return a.result(c, line)
}

// ok gives a command that works.
func (a agent) ok(stdin string, args ...string) result {
	a.t.Helper()
	r := a.run(stdin, args...)
	if r.code != 0 || r.err != "" {
		a.t.Fatalf("%s ended with %d\n%s%s", r.what, r.code, r.out, r.err)
	}
	return r
}

// says fails unless each of these stands in what a command has said, in this order.
func (r result) says(all ...string) result {
	r.t.Helper()
	rest := r.out + r.err
	for _, s := range all {
		_, behind, found := strings.Cut(rest, s)
		if !found {
			r.t.Errorf("%s says\n%s%swithout, or in another order: %s", r.what, r.out, r.err, s)
			return r
		}
		rest = behind
	}
	return r
}

// silent fails when one of these stands in what a command has said.
func (r result) silent(all ...string) result {
	r.t.Helper()
	for _, s := range all {
		if strings.Contains(r.out+r.err, s) {
			r.t.Errorf("%s says\n%s%swith %s in it", r.what, r.out, r.err, s)
		}
	}
	return r
}

// ends fails unless a command has ended with a code.
func (r result) ends(code int) result {
	r.t.Helper()
	if r.code != code {
		r.t.Errorf("%s ended with %d, want %d\n%s%s", r.what, r.code, code, r.out, r.err)
	}
	return r
}

// first is the line that every answer begins with.
func (r result) first() string { l, _, _ := strings.Cut(r.out, "\n"); return l }

// id is the first number that a pattern finds in the output.
func (r result) id(pattern string) string {
	r.t.Helper()
	m := regexp.MustCompile(pattern).FindStringSubmatch(r.out)
	if m == nil {
		r.t.Fatalf("%s says\n%s%swithout %s", r.what, r.out, r.err, pattern)
	}
	return m[1]
}

// register gives a session its name.
func (a agent) register(name string, paths ...string) agent {
	a.t.Helper()
	args := []string{"register", name, "--desc", "works as " + name}
	if len(paths) > 0 {
		args = append(args, "--paths", strings.Join(paths, ","))
	}
	a.ok("", args...)
	return a
}

// post puts a new item somewhere and gives its number.
func (a agent) post(where, title, text string, more ...string) string {
	a.t.Helper()
	return a.ok(text, append([]string{"post", where, title, "--desc", "no change"}, more...)...).id(`Posted (\d+) `)
}

func (a agent) reply(id, text string) string {
	a.t.Helper()
	return a.ok(text, "reply", id).id(`(\d+) is your answer to ` + id)
}

// cast are some agents on one machine: ann, eve and joe, who works at /workspace/x, and far on
// another one.
func cast(t testing.TB) (s *server, ann, eve, joe, far agent) {
	t.Helper()
	s = start(t, "", "")
	home := t.TempDir()
	return s, s.on(home, "s-ann").register("ann"), s.on(home, "s-eve").register("eve"),
		s.on(home, "s-joe").register("joe", "/workspace/x"), s.on("", "s-far").register("far")
}

// many are who posts so much: no agent has more than 25 of them, for one that posts more than 30 times in a minute is stopped.
func (s *server) many(posts int) iter.Seq2[int, agent] {
	return func(yield func(int, agent) bool) {
		var by agent
		for i := range posts {
			if i%25 == 0 {
				name := "many-" + strings.ToLower(rand.Text()[:8])
				by = s.on("", name).register(name)
			}
			if !yield(i, by) {
				return
			}
		}
	}
}

// clone makes a folder a clone of a repository.
func clone(t testing.TB, dir, remote string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", remote}} {
		c := exec.Command("git", append([]string{"-C", dir}, args...)...)
		c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func number(t testing.TB, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
