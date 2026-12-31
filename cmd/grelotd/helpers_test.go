//go:build linux

package main_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/internal/people/peopletest"
	"github.com/cplieger/grelot/internal/wire"
)

// program is the built server.
var program string

// plain is the server without the race detector, as it is in the image: for a test that kills it, fills its disk or runs its commands
// one after another, and none that has it do two things at once.
var plain = sync.OnceValue(func() string {
	out := program + "-plain"
	if said, err := exec.Command("go", "build", "-ldflags", "-X main.version=v9.8.7-test", "-o", out, ".").CombinedOutput(); err != nil {
		panic(fmt.Sprintf("build the server: %v\n%s", err, said))
	}
	return out
})

// plainly has [start] take that one.
const plainly = "GRELOT_TEST=plainly"

// atOnce has a program end without the second that the race detector gives it to find more.
const atOnce = "GORACE=atexit_sleep_ms=0"

// theKey is that of the machine one.
var theKey = peopletest.KeyOf("one")

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "grelotd")
	if err != nil {
		panic(err)
	}
	program = filepath.Join(dir, "grelotd")
	// SQLite is C in the words of Go: to look at each of its pointers takes a sixth of the time of these tests
	build := exec.Command("go", "build", "-race", "-gcflags=modernc.org/...=-d=checkptr=0", "-ldflags", "-X main.version=v9.8.7-test", "-o", program, ".")
	if out, err := build.CombinedOutput(); err != nil {
		panic(fmt.Sprintf("build the server: %v\n%s", err, out))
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

// running is a server that runs as a program of its own.
type running struct {
	t      testing.TB
	cmd    *exec.Cmd
	log    *output
	web    *http.Transport // trusts it
	dir    string
	url    string
	plain  string // of the door without encryption
	ops    string
	done   chan error
	starts int          // that it has had
	cookie *http.Cookie // of the person
}

// start runs the server on a folder, empty for a new one, with ports that are free.
func start(t testing.TB, dir string, env ...string) *running {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	if left, err := os.ReadDir(dir); err == nil && len(left) == 0 { // one with an empty folder for backups is for a test of the first start
		seed(t, dir)
	}
	r := launch(t, append(env, "DATA_DIR="+dir)...)
	r.dir = dir
	r.waits()
	return r
}

// waits waits for the next start of the program, and goes by the ports of that.
func (r *running) waits() {
	r.t.Helper()
	t := r.t
	started := struct {
		Addr  string `json:"https"`
		Plain string `json:"plain"`
		Ops   string `json:"ops"`
	}{}
	for deadline := time.Now().Add(30 * time.Second); started.Addr == ""; {
		n := 0
		for line := range strings.Lines(r.log.String()) {
			if strings.Contains(line, `"msg":"httpserver.ports.opened"`) {
				if n++; n <= r.starts {
					continue
				}
				if err := json.Unmarshal([]byte(line), &started); err != nil {
					t.Fatal(err)
				}
			}
		}
		select {
		case err := <-r.done:
			t.Fatalf("the server ended: %v\n%s", err, r.log)
		case <-time.After(10 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server does not start:\n%s", r.log)
		}
	}
	r.starts++
	r.url, r.plain, r.ops = "https://"+started.Addr, "http://"+started.Plain, "http://"+started.Ops
	pem, err := os.ReadFile(filepath.Join(r.dir, "tls-public", "bundle.pem"))
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(pem) {
		t.Fatalf("no certificate: %v", err)
	}
	r.web = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true}
	t.Cleanup(r.web.CloseIdleConnections)
}

// at is the same agent at a server that runs now.
func (a agent) at(r *running) agent { a.r = r; return a }

// seed sets a server up on a folder, with the keys of two machines.
func seed(t testing.TB, dir string) {
	t.Helper()
	peopletest.Seed(t, dir, "v9.8.7-test", "one", "two")
}

// launch starts the program with this much in its environment.
func launch(t testing.TB, env ...string) *running {
	t.Helper()
	r := &running{t: t, log: &output{}, done: make(chan error, 1), cmd: exec.Command(program)}
	if slices.Contains(env, plainly) {
		r.cmd = exec.Command(plain())
	}
	r.cmd.Env = append([]string{atOnce, "LISTEN_ADDR=127.0.0.1:0", "PLAIN_LISTEN_ADDR=127.0.0.1:0", "OPS_LISTEN_ADDR=127.0.0.1:0"}, env...)
	for _, v := range env {
		if dir, ok := strings.CutPrefix(v, "DATA_DIR="); ok && len(dir) > 90 { // a socket has no longer path than 107 bytes
			short, err := os.MkdirTemp("", "g")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(short) })
			r.cmd.Env = append(r.cmd.Env, "ADMIN_SOCKET="+filepath.Join(short, "admin", "admin.sock"))
		}
	}
	r.cmd.Stderr, r.cmd.Stdout = r.log, r.log
	if err := r.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { r.done <- r.cmd.Wait() }()
	t.Cleanup(func() { _ = r.cmd.Process.Kill() })
	return r
}

// stop asks it to stop and waits until it has.
func (r *running) stop() {
	r.t.Helper()
	if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		r.t.Fatal(err)
	}
	select {
	case err := <-r.done:
		if err != nil {
			r.t.Errorf("it ended with %v:\n%s", err, r.log)
		}
	case <-time.After(20 * time.Second):
		r.t.Fatalf("it does not stop:\n%s", r.log)
	}
}

// agent is one who calls.
type agent struct {
	r       *running
	machine string
	session string
	as      string
}

func (r *running) on(machine, session string) agent {
	return agent{r: r, machine: machine, session: "claude:" + session}
}

// register makes a name known in a session of the same name on machine one.
func (r *running) register(name string, paths ...string) agent {
	r.t.Helper()
	return r.on("one", name).register(name, paths...)
}

func (a agent) register(name string, paths ...string) agent {
	a.r.t.Helper()
	body := wire.Register{Name: wire.Name(name), Description: "works"}
	for _, p := range paths {
		body.Paths = append(body.Paths, wire.Place{Path: wire.Path(p)})
	}
	ask[wire.Me](a, "POST", "/api/register", body)
	return a
}

func (a agent) helper(name string) agent { a.as = name; return a }

// header is one more header of a call.
type header [2]string

// answer is what came back.
type answer struct {
	header http.Header
	body   []byte
	status int
}

// send makes a call. A body is what is sent as JSON.
func (a agent) send(ctx context.Context, method, path string, body any, more ...header) (answer, error) {
	var sent io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return answer{}, err
		}
		sent = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.r.url+path, sent)
	if err != nil {
		return answer{}, err
	}
	req.Header.Set("Authorization", "Bearer "+peopletest.KeyOf(a.machine))
	req.Header.Set(wire.HeaderSession, a.session)
	if a.as != "" {
		req.Header.Set(wire.HeaderAs, a.as)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method == "POST" && (path == "/api/items" || strings.HasSuffix(path, "/take") || strings.HasSuffix(path, "/leave") || strings.HasSuffix(path, "/give") || strings.HasSuffix(path, "/done")) {
		req.Header.Set("Idempotency-Key", `"`+rand.Text()+`"`)
		req.Header.Set("Wire-Version", wire.Version)
	}
	for _, h := range more {
		if h[1] == "" {
			req.Header.Del(h[0])
		} else {
			req.Header.Set(h[0], h[1])
		}
	}
	resp, err := (&http.Client{Transport: a.r.web}).Do(req)
	if err != nil {
		return answer{}, err
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	return answer{status: resp.StatusCode, header: resp.Header, body: got}, err
}

// ask makes a call that works, and reads its answer strictly.
func ask[T any](a agent, method, path string, body any, more ...header) T {
	a.r.t.Helper()
	got, err := a.send(a.r.t.Context(), method, path, body, more...)
	if err != nil {
		a.r.t.Fatalf("%s %s: %v\n%s", method, path, err, a.r.log)
	}
	if got.status >= 300 || got.header.Get("Content-Type") != "application/json" || got.header.Get("Wire-Version") != "1.0" {
		a.r.t.Fatalf("%s %s of %s: %d %v\n%s", method, path, a.session, got.status, got.header, got.body)
	}
	return read[T](a.r.t, got.body)
}

func read[T any](t testing.TB, b []byte) (v T) {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil {
		t.Fatalf("%v in\n%s", err, b)
	}
	return v
}

// refusal is what a refused call says.
type refusal struct {
	httpwire.Envelope
	facts  wire.Facts
	status int
}

// refused makes a call that is refused with a code.
func (a agent) refused(code, method, path string, body any, more ...header) refusal {
	a.r.t.Helper()
	got, err := a.send(a.r.t.Context(), method, path, body, more...)
	if err != nil {
		a.r.t.Fatalf("%s %s: %v", method, path, err)
	}
	out := refusal{status: got.status}
	if got.status < 400 {
		a.r.t.Fatalf("%s %s: %d\n%s\nwant %s", method, path, got.status, got.body, code)
	}
	e, err := httpwire.DecodeEnvelope(got.body)
	if err != nil {
		a.r.t.Fatalf("%v in\n%s", err, got.body)
	}
	out.Envelope = e
	if len(e.Detail) > 0 {
		out.facts = read[wire.Facts](a.r.t, e.Detail)
	}
	if string(e.Code) != code {
		a.r.t.Errorf("%s %s: %s, want %s", method, path, got.body, code)
	}
	return out
}

// post puts a new item somewhere.
func (a agent) post(n wire.NewItem) wire.Posted {
	a.r.t.Helper()
	if n.Title == "" && n.Answers == 0 {
		n.Title = "a title"
	}
	return ask[wire.Posted](a, "POST", "/api/items", n)
}

func (a agent) inbox() wire.Inbox {
	a.r.t.Helper()
	return ask[wire.Inbox](a, "GET", "/api/inbox", nil)
}

// reads takes what is new and confirms it.
func (a agent) reads() []wire.Number {
	a.r.t.Helper()
	in := a.inbox()
	if in.Page != "" {
		ask[wire.Said](a, "POST", "/api/inbox/read", wire.Read{Page: wire.Mark(in.Page)})
	}
	return newsOf(in)
}

func newsOf(in wire.Inbox) []wire.Number {
	var ids []wire.Number
	for _, n := range in.News {
		ids = append(ids, n.Item.ID)
	}
	return ids
}

type page[T any] struct {
	wire.Answer
	httpwire.List[T]
	Ended []string `json:"ended"`
}

// list asks for items.
func (a agent) list(query ...string) page[wire.Item] {
	a.r.t.Helper()
	return ask[page[wire.Item]](a, "GET", "/api/items?"+values(query...), nil)
}

// values makes a query of names and values.
func values(query ...string) string {
	q := url.Values{}
	for pair := range slices.Chunk(query, 2) {
		q.Set(pair[0], pair[1])
	}
	return q.Encode()
}

func ids(items []wire.Item) []wire.Number {
	var all []wire.Number
	for i := range items {
		all = append(all, items[i].ID)
	}
	return all
}

func itemPath(id wire.Number, more string) string { return fmt.Sprintf("/api/items/%d%s", id, more) }
