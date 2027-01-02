//go:build linux

package main_test

import (
	"bytes"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/access/totp"
	"github.com/cplieger/grelot/internal/wire"
)

const (
	me       = "me@home.example"
	password = "a sentinel of four words"
)

// browser is where the person signs in. It keeps its cookies.
type browser struct {
	t      *testing.T
	client *http.Client
	url    string
	secret []byte // of the authenticator app
	used   int64  // the newest code that it has given
	saved  string // the recovery code
	who    string // whose account the page is for
}

func (r *running) browser() *browser {
	jar, err := cookiejar.New(nil)
	if err != nil {
		r.t.Fatal(err)
	}
	return &browser{t: r.t.(*testing.T), client: &http.Client{Transport: r.web, Jar: jar}, url: r.url}
}

// signIn is what a step of a sign-in answers.
type signIn struct {
	Code    string `json:"code"`
	Reason  string `json:"reason"`
	Pending *struct {
		Ticket string `json:"ticket"`
	} `json:"pending"`
	SignedIn *struct {
		RecoveryCode string `json:"recovery_code"`
	} `json:"signed_in"`
	Text  string `json:"text"`
	Token bool   `json:"setup_token_required"`
	Setup bool   `json:"setup_required"`
	Back  bool   `json:"restored"`
}

// call makes a call as a page does, with one more header.
func (b *browser) call(method, path string, body any, more ...string) (int, []byte) {
	b.t.Helper()
	var sent io.Reader
	if body != nil {
		text, err := json.Marshal(body)
		if err != nil {
			b.t.Fatal(err)
		}
		sent = bytes.NewReader(text)
	}
	req, err := http.NewRequestWithContext(b.t.Context(), method, b.url+path, sent)
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if b.who != `""` && b.who != "" { // an empty hint is nobody, whom no request may name
		req.Header.Set("Account-Expect", b.who)
	}
	for i := 0; i+1 < len(more); i += 2 {
		req.Header.Set(more[i], more[i+1])
	}
	resp, err := b.client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	b.who = resp.Header.Get("Account-Hint")
	return resp.StatusCode, got
}

func (b *browser) step(path string, body any) (s signIn) {
	b.t.Helper()
	method := http.MethodPost
	if body == nil {
		method = http.MethodGet
	}
	_, got := b.call(method, "/api/auth/"+path, body)
	if err := json.Unmarshal(got, &s); err != nil {
		b.t.Fatalf("%s: %v in %s", path, err, got)
	}
	return s
}

// code is a new one of the authenticator app.
func (b *browser) code() string {
	b.used = max(totp.Step(time.Now()), b.used+1)
	return totp.Code(b.secret, b.used)
}

// setUp makes the first person, with a second factor.
func (b *browser) setUp(token string) {
	b.t.Helper()
	s := b.step("setup/password", map[string]string{"username": me, "password": password, "token": token})
	if s.Pending == nil {
		b.t.Fatalf("the setup answers %+v", s)
	}
	b.enrol(s.Pending.Ticket)
}

// enrol adds an authenticator app.
func (b *browser) enrol(ticket string) {
	b.t.Helper()
	begun := b.step("pending/totp/begin", map[string]string{"ticket": ticket})
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.ReplaceAll(begun.Text, " ", "")))
	if err != nil {
		b.t.Fatalf("%v in %+v", err, begun)
	}
	b.secret, b.used = secret, 0
	done := b.step("pending/totp/finish", map[string]string{"ticket": ticket, "code": b.code()})
	if done.SignedIn == nil || done.SignedIn.RecoveryCode == "" {
		b.t.Fatalf("the second factor answers %+v", done)
	}
	b.saved = done.SignedIn.RecoveryCode
}

// key makes a key for a machine.
func (b *browser) key(machine string) string {
	b.t.Helper()
	var made struct {
		Key string `json:"key"`
	}
	status, got := b.call(http.MethodPost, "/api/auth/apikeys", map[string]any{"label": machine, "rights": []string{"use"}})
	if err := json.Unmarshal(got, &made); err != nil || status != http.StatusCreated {
		b.t.Fatalf("no key: %d %s", status, got)
	}
	return made.Key
}

// nobody is the folder of a server that nobody has set up.
func nobody(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "backups"), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func withKey(key string) header { return header{"Authorization", "Bearer " + key} }

// "The first start by the calls alone: the person, the address, the first key", at home without a code, also when the nightly backup
// of the new store is there already, and finished after it broke off. Then the key file goes: "nobody comes in by the password
// alone", the machines go on, and the person makes another key on the server.
func TestFirstStart(t *testing.T) {
	r := start(t, nobody(t))
	for _, status := range []string{"401", "403", "429"} { // or the first burst is no increase for the alarm
		for _, step := range []string{"password", "code"} {
			if line := `grelot_http_requests_total{code="` + status + `",method="POST",refusal="",route="/api/auth/login/` + step + `"} 0`; !strings.Contains(r.page(), "\n"+line+"\n") {
				t.Errorf("a new server has no %s", line)
			}
		}
	}
	b := r.browser()
	time.Sleep(300 * time.Millisecond) // the first round was long ago then
	if strings.Contains(r.log.String(), `"msg":"backup.made"`) {
		t.Error("it makes a backup before anybody has an account")
	}
	if s := b.step("state", nil); !s.Setup || s.Token || s.Back {
		t.Fatalf("a new server says %+v", s)
	}
	if !strings.Contains(r.log.String(), `"msg":"access.setup.open"`) {
		t.Errorf("the log does not say how the first person gets in:\n%s", r.log)
	}
	if s := b.step("setup/password", map[string]string{"username": me, "password": password}); s.Pending == nil {
		t.Fatalf("the setup answers %+v", s)
	}
	r.stop() // before there is a second factor
	r = start(t, r.dir)
	b = r.browser()
	if s := b.step("state", nil); !s.Setup {
		t.Fatalf("a setup that broke off is over: %+v", s)
	}
	b.setUp("")
	if s := r.browser().step("setup/password", map[string]string{"username": "you@home.example", "password": password}); s.Code != "auth_setup_complete" {
		t.Errorf("a second person is answered %+v", s)
	}
	key := b.key("laptop")
	ask[wire.Me](r.on("", "ann"), "POST", "/api/register", wire.Register{Name: "ann", Description: "works"}, withKey(key))
	r.stop()

	file := filepath.Join(r.dir, "keys", "grelot.key")
	if err := os.Rename(file, file+".away"); err != nil {
		t.Fatal(err)
	}
	r = start(t, r.dir)
	b2 := r.browser()
	b2.secret, b2.used, b2.saved = b.secret, b.used, b.saved
	b2.call(http.MethodPost, "/api/auth/login/password", map[string]string{"username": me, "password": "sentinel, not mine"})
	if line := regexp.MustCompile(`grelot_http_requests_total\{[^}]*code="401"[^}]*route="/api/auth/login/password"\} 1`); !line.MatchString(r.page()) {
		t.Errorf("the alarm GrelotSignInsRefused cannot count a wrong password: %s", r.page())
	}
	first := b2.step("login/password", map[string]string{"username": me, "password": password})
	if first.SignedIn != nil || first.Pending == nil {
		t.Fatalf("the password alone answers %+v", first)
	}
	if s := b2.step("login/code", map[string]string{"ticket": first.Pending.Ticket, "code": b2.code()}); s.Code != "auth_second_factor_unavailable" {
		t.Errorf("a code without the key is answered %+v", s)
	}
	if status, got := b2.call(http.MethodGet, "/api/auth/me", nil); status != http.StatusUnauthorized {
		t.Errorf("somebody is signed in: %d %s", status, got)
	}
	ask[wire.Me](r.on("", "ann"), "GET", "/api/me", nil, withKey(key))
	r.unwell("key_file_missing", "grelotd admin new-key")
	if _, err := os.Stat(file); err == nil {
		t.Error("it has made another key by itself")
	}
	if said := done(t, r.dir, "admin", "new-key"); said == "" {
		t.Error("the new key is made without a word")
	}
	r.stop()
	r = start(t, r.dir)
	b2.url, b2.client = r.url, r.browser().client
	again := b2.step("login/password", map[string]string{"username": me, "password": password})
	if again.Pending == nil {
		t.Fatalf("after the new key %+v", again)
	}
	enrol := b2.step("login/recovery-code", map[string]string{"ticket": again.Pending.Ticket, "code": b2.saved})
	if enrol.Pending == nil {
		t.Fatalf("the recovery code answers %+v", enrol)
	}
	b2.enrol(enrol.Pending.Ticket)
	ask[wire.Me](r.on("", "ann"), "GET", "/api/me", nil, withKey(key))
	for _, secret := range []string{password, key, b.saved, b2.saved} {
		if strings.Contains(r.log.String(), secret) {
			t.Error("a secret is in the log")
		}
	}
}

// unwell looks whether the health of the server names this check, with what helps.
func (r *running) unwell(check, helps string) {
	r.t.Helper()
	resp, err := http.Get(r.ops + "/healthz")
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	if says, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Health-Failing") != check || !strings.Contains(string(says), helps) {
		r.t.Errorf("its health is %d of %q: %s", resp.StatusCode, resp.Header.Get("Health-Failing"), says)
	}
}

// "A foreign one before the second start": the server says whose key it is, goes on without it and makes no other. With its own file
// back everything opens as before.
func TestKeyFile_foreign(t *testing.T) {
	r := start(t, nobody(t))
	b := r.browser()
	b.setUp("")
	other := start(t, nobody(t))
	r.stop()
	other.stop()
	file := filepath.Join(r.dir, "keys", "grelot.key")
	own, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := os.ReadFile(filepath.Join(other.dir, "keys", "grelot.key"))
	if err != nil {
		t.Fatal(err)
	}
	signIn := func(r *running) signIn {
		b.url, b.client = r.url, r.browser().client
		first := b.step("login/password", map[string]string{"username": me, "password": password})
		if first.Pending == nil {
			t.Fatalf("the password alone answers %+v", first)
		}
		return b.step("login/code", map[string]string{"ticket": first.Pending.Ticket, "code": b.code()})
	}

	if err := os.WriteFile(file, foreign, 0o600); err != nil {
		t.Fatal(err)
	}
	r = start(t, r.dir)
	if s := signIn(r); s.Code != "auth_second_factor_unavailable" {
		t.Errorf("a code with the key of another server is answered %+v", s)
	}
	b.used-- // nobody has looked at that code
	r.unwell("key_file_foreign", "belongs to another server")
	if !strings.Contains(r.log.String(), `"msg":"key.file.foreign"`) {
		t.Errorf("the log does not say it: %s", r.log)
	}
	if says := r.page(); !strings.Contains(says, `grelot_errors_logged_total{event="key.file.foreign"} 1`) {
		t.Errorf("its line at ERROR is not counted:\n%s", says)
	}
	if code, said := command(t, r.dir, "admin", "new-key"); code == 0 || !strings.Contains(said, "key_there") {
		t.Errorf("it makes another key while a file is there: %d %s", code, said)
	}
	r.stop()
	if is, err := os.ReadFile(file); err != nil || !bytes.Equal(is, foreign) {
		t.Errorf("the file is another one now, %v", err)
	}

	store := filepath.Join(r.dir, "sqlite-live", "grelot.db")
	whole, err := os.ReadFile(store)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store, []byte("sentinel: no database any more"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = start(t, r.dir)
	if s := signIn(r); s.Code != "auth_second_factor_unavailable" {
		t.Errorf("beside a damaged store a code with that key is answered %+v", s)
	}
	b.used--
	for _, line := range []string{`"msg":"key.file.foreign"`, `"msg":"key.file.unchecked"`} {
		if !strings.Contains(r.log.String(), line) {
			t.Errorf("beside a damaged store the log has no %s: %s", line, r.log)
		}
	}
	r.stop()
	if err := os.WriteFile(store, whole, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(file, own, 0o600); err != nil {
		t.Fatal(err)
	}
	if s := signIn(start(t, r.dir)); s.SignedIn == nil {
		t.Errorf("with its own key again a code is answered %+v", s)
	}
}

// What the authenticator app shares with the server is in no backup, and a restore and the way back carry it over: the person signs in
// with password and code after each.
func TestRestore_codeStillCounts(t *testing.T) {
	t.Parallel()
	r := start(t, nobody(t))
	b := r.browser()
	b.setUp("")
	key := withKey(b.key("laptop"))
	ann := r.on("", "ann")
	ask[wire.Me](ann, "POST", "/api/register", wire.Register{Name: "ann", Description: "as it was"}, key)
	r.stop()
	name := saved(t, r.dir)
	r = start(t, r.dir)
	ann = ann.at(r)
	ask[wire.Me](ann, "POST", "/api/me/change", wire.ChangeMe{Description: "changed since"}, key)
	r.stop()
	for i, does := range [][]string{{"restore", name, strings.Replace(name, "grelot-", "grelot-accounts-", 1)}, {"back"}} {
		done(t, r.dir, append([]string{"store"}, does...)...)
		r = start(t, r.dir)
		b.url, b.client, b.who = r.url, r.browser().client, ""
		first := b.step("login/password", map[string]string{"username": me, "password": password})
		if first.Pending == nil {
			t.Fatalf("after %q the password is answered %+v", does, first)
		}
		for totp.Step(time.Now()) < b.used { // a code counts once, and only one step ahead
			time.Sleep(100 * time.Millisecond)
		}
		if s := b.step("login/code", map[string]string{"ticket": first.Pending.Ticket, "code": b.code()}); s.SignedIn == nil {
			t.Errorf("after %q the code is answered %+v", does, s)
		}
		want := []string{"as it was", "changed since"}[i]
		if all := ask[page[wire.Agent]](ann.at(r), "GET", "/api/agents?name=ann", nil, key); len(all.Items) != 1 || all.Items[0].Description != want {
			t.Errorf("after %q ann is %+v, want %q", does, all.Items, want)
		}
		r.stop()
	}
}

// From elsewhere the setup asks for the code of the server: through a proxy that says so, and through one that nobody has named.
// Another website gets nothing, not even with the code.
func TestFirstStart_fromElsewhere(t *testing.T) {
	r := start(t, nobody(t))
	b := r.browser()
	first := map[string]string{"username": me, "password": password}
	for _, via := range [][]string{{"X-Forwarded-For", "203.0.113.9"}, {"Forwarded", "for=203.0.113.9"}} {
		if status, got := b.call(http.MethodPost, "/api/auth/setup/password", first, via...); status != http.StatusUnauthorized || !strings.Contains(string(got), "auth_setup_token_required") {
			t.Errorf("with %q it answers %d %s", via, status, got)
		}
	}
	first["token"] = strings.TrimSpace(output1(t, r, "admin", "setup-token"))
	if status, got := b.call(http.MethodPost, "/api/auth/setup/password", first, "Sec-Fetch-Site", "cross-site", "Origin", "https://elsewhere.example"); status != http.StatusForbidden || !strings.Contains(string(got), "auth_cross_origin") {
		t.Errorf("another website gets %d %s", status, got)
	}
	if status, got := b.call(http.MethodPost, "/api/auth/setup/password", first, "X-Forwarded-For", "203.0.113.9"); status != http.StatusOK {
		t.Errorf("with the code it answers %d %s", status, got)
	}
}

// Two who set it up at once are not two persons, and the second one learns that somebody was first.
func TestFirstStart_twiceAtOnce(t *testing.T) {
	r := start(t, nobody(t))
	var pages [2]*browser
	var tickets [2]string
	for i := range pages {
		pages[i] = r.browser()
		tickets[i] = pages[i].step("setup/password", map[string]string{"username": fmt.Sprintf("me%d@home.example", i), "password": password}).Pending.Ticket
		begun := pages[i].step("pending/totp/begin", map[string]string{"ticket": tickets[i]})
		secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.ReplaceAll(begun.Text, " ", "")))
		if err != nil {
			t.Fatal(err)
		}
		pages[i].secret = secret
	}
	var ends [2]signIn
	var all sync.WaitGroup
	for i := range pages {
		all.Go(func() {
			ends[i] = pages[i].step("pending/totp/finish", map[string]string{"ticket": tickets[i], "code": pages[i].code()})
		})
	}
	all.Wait()
	in := 0
	for i := range ends {
		if ends[i].SignedIn != nil {
			in++
		} else if s := pages[i].step("setup/password", map[string]string{"username": "me2@home.example", "password": password}); s.Code != "auth_setup_complete" {
			t.Errorf("the other one is answered %+v, and then %+v", ends[i], s)
		}
	}
	if in != 1 {
		t.Errorf("%d are signed in: %+v", in, ends)
	}
}

// At home the setup asks for a code in two cases: a backup of an older grelot lies in the folder, or the accounts were reset. From
// elsewhere it always does. With the code the backup comes back, and the person is the one of before.
func TestFirstStart_code(t *testing.T) {
	r := start(t, nobody(t))
	b := r.browser()
	b.setUp("")
	key := b.key("laptop")
	ann := r.on("", "ann")
	ask[wire.Me](ann, "POST", "/api/register", wire.Register{Name: "ann", Description: "works"}, withKey(key))
	id := ask[wire.Posted](ann, "POST", "/api/items", wire.NewItem{Path: "/workspace/x", Title: "a plan", Document: true}, withKey(key)).Item.ID
	r.stop()
	done(t, r.dir, "store", "backup")

	fresh := nobody(t)
	files, err := filepath.Glob(filepath.Join(r.dir, "backups", "*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		text, err := os.ReadFile(f)
		if err == nil {
			err = os.WriteFile(filepath.Join(fresh, "backups", filepath.Base(f)), text, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	r = start(t, fresh)
	b = r.browser()
	if s := b.step("state", nil); !s.Setup || !s.Token {
		t.Fatalf("beside a backup it says %+v", s)
	}
	lost := func(r *running) bool {
		return strings.Contains(r.page(), `grelot_condition{code="store_lost",id="grelot"} 1`)
	}
	r.stop()
	if r = start(t, fresh); !lost(r) {
		t.Error("the second start does not know any more that the data is gone")
	}
	b = r.browser()
	if s := b.step("setup/password", map[string]string{"username": me, "password": password}); s.Code != "auth_setup_token_required" {
		t.Errorf("without the code %+v", s)
	}
	code := strings.TrimSpace(output1(t, r, "admin", "setup-token"))
	var list struct {
		Runs []struct {
			Run  string   `json:"run"`
			Asks []string `json:"asks"`
		} `json:"runs"`
	}
	status, got := b.call(http.MethodGet, "/api/backups/setup/runs", nil, "X-Auth-Setup-Token", code)
	if err := json.Unmarshal(got, &list); err != nil || status != http.StatusOK || len(list.Runs) == 0 {
		t.Fatalf("the backups are %d %s", status, got)
	}
	if status, got := b.call(http.MethodGet, "/api/backups/setup/runs", nil); status != http.StatusForbidden {
		t.Errorf("the backups without the code: %d %s", status, got)
	}
	run := list.Runs[len(list.Runs)-1]
	until(t, "the first backup of the empty store is over", func() bool {
		status, got = b.call(http.MethodPost, "/api/backups/setup/restore", map[string]any{"run": run.Run, "wish": strings.Repeat("sentinel", 3), "agreed": run.Asks}, "X-Auth-Setup-Token", code)
		return !strings.Contains(string(got), "backup_running")
	})
	if status != http.StatusAccepted {
		t.Fatalf("the restore is answered %d %s", status, got)
	}
	r.waits()
	b.url, b.client = r.url, r.browser().client
	if s := b.step("state", nil); !s.Setup || !s.Token || !s.Back {
		t.Fatalf("after the restore it says %+v", s)
	}
	b.setUp(strings.TrimSpace(output1(t, r, "admin", "setup-token")))
	newKey := b.key("laptop")
	if got := ask[wire.Shown](ann.at(r), "GET", itemPath(id, ""), nil, withKey(newKey)); got.Item.Title != "a plan" || got.Item.Owner != "ann" {
		t.Errorf("ann has %+v", got.Item)
	}
	ann.at(r).refused("auth_key_invalid", "GET", "/api/me", nil, withKey(key))

	r.stop()
	said := done(t, r.dir, "store", "reset", "accounts")
	r = start(t, r.dir)
	b = r.browser()
	if s := b.step("state", nil); !s.Setup || !s.Token {
		t.Fatalf("after the reset it says %+v", s)
	}
	if !strings.Contains(said, "grelotd admin set-address") || !strings.Contains(said, "proxies") {
		t.Errorf("it does not say that the way to the server is gone too: %s", said)
	}
	lines := strings.Split(strings.TrimSpace(said), "\n")
	b.setUp(strings.TrimSpace(lines[len(lines)-1]))
}

// "The store knows a machine and nobody has an account": then somebody was there before, and a new person needs the code at home too,
// however the accounts went.
func TestFirstStart_afterAReset(t *testing.T) {
	t.Parallel()
	asks := func(t *testing.T, r *running, code string) {
		t.Helper()
		b := r.browser()
		if s := b.step("state", nil); !s.Setup || !s.Token {
			t.Errorf("it says %+v, want one that asks for the code", s)
		}
		if s := b.step("setup/password", map[string]string{"username": me, "password": password}); s.Code != "auth_setup_token_required" {
			t.Errorf("without the code %+v", s)
		}
		if code != "" {
			b.setUp(code)
		}
	}
	t.Run("both files", func(t *testing.T) {
		t.Parallel()
		r := start(t, "")
		r.register("ann")
		r.stop()
		said := strings.Split(strings.TrimSpace(done(t, r.dir, "store", "reset", "grelot", "accounts")), "\n")
		asks(t, start(t, r.dir), said[len(said)-1])
	})
	t.Run("one that broke off", func(t *testing.T) {
		t.Parallel()
		r := start(t, nobody(t))
		r.stop()
		alter(t, r.dir, "insert into machines(name, key, created_at) values('laptop', '7', 1)")
		asks(t, start(t, r.dir), "")
	})
}

// backedUp makes a backup as the person does, who tries again while the server makes one of its own, and is its name.
func (r *running) backedUp() (run string) {
	r.t.Helper()
	var a struct {
		Attempt string `json:"attempt"`
		Run     string `json:"run"`
		Failed  string `json:"failed"`
		Ended   string `json:"ended"`
	}
	read := func(got answer) {
		a.Attempt, a.Run, a.Failed, a.Ended = "", "", "", ""
		if err := json.Unmarshal(got.body, &a); err != nil {
			r.t.Fatal(err)
		}
	}
	until(r.t, "a backup is made", func() bool {
		if read(r.asPerson("POST", "/api/backups/make", map[string]any{})); a.Attempt == "" {
			return false
		}
		until(r.t, "the attempt has ended", func() bool {
			read(r.asPerson("GET", "/api/backups/attempts/"+a.Attempt, nil))
			return a.Ended != ""
		})
		return a.Failed == "" && a.Run != ""
	})
	return a.Run
}

// "A restore: today's person and keys stay, agents go on, a key made after the backup still works, one taken back before stays taken
// back." The person asks for it, and the server starts again by itself.
func TestRestore_byThePerson(t *testing.T) {
	r := start(t, "")
	ann := r.register("ann")
	id := ann.post(wire.NewItem{Path: "/workspace/x", Title: "a plan", Document: true}).Item.ID
	made := r.asPerson("POST", "/api/auth/apikeys", map[string]any{"label": "gone", "rights": []string{"use"}})
	var gone struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(made.body, &gone); err != nil {
		t.Fatal(err)
	}
	byHand := r.backedUp()
	files, err := filepath.Glob(filepath.Join(r.dir, "backups", "grelot-*.db"))
	if err != nil || len(files) < 4 {
		t.Fatalf("the backups are %q: %v", files, err)
	}
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(text, []byte(gone.Key)) {
			t.Errorf("a key is in %s", file)
		}
	}
	if got := r.asPerson("GET", "/api/settings/export", nil); bytes.Contains(got.body, []byte(gone.Key)) || strings.Contains(r.log.String(), gone.Key) {
		t.Error("a key is in the settings or in the log")
	}
	if got := r.asPerson("DELETE", fmt.Sprintf("/api/auth/apikeys/%d", r.keyOf("gone")), nil); got.status >= 300 {
		t.Fatalf("%d %s", got.status, got.body)
	}
	made = r.asPerson("POST", "/api/auth/apikeys", map[string]any{"label": "later", "rights": []string{"use"}})
	var later struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(made.body, &later); err != nil {
		t.Fatal(err)
	}
	after := ann.post(wire.NewItem{Path: "/workspace/x", Title: "since then"}).Item.ID
	wish := map[string]any{"run": byHand, "wish": strings.Repeat("sentinel", 3)}
	ann.refused("person_required", "POST", "/api/backups/restore", wish)
	if got := r.asPerson("POST", "/api/backups/restore", wish); got.status != http.StatusAccepted {
		t.Fatalf("the restore is answered %d %s", got.status, got.body)
	}
	r.waits()
	ann = ann.at(r)
	if got := ask[wire.Me](ann, "GET", "/api/me", nil); got.Status.Name != "ann" {
		t.Errorf("ann is %+v", got)
	}
	if got := ask[wire.Shown](ann, "GET", itemPath(id, ""), nil); got.Item.Owner != "ann" {
		t.Errorf("the plan is %+v", got.Item)
	}
	ann.refused("no_item", "GET", itemPath(after, ""), nil)
	ask[wire.Me](r.on("", "joe"), "POST", "/api/register", wire.Register{Name: "joe", Description: "x"}, withKey(later.Key))
	ann.refused("auth_key_invalid", "GET", "/api/me", nil, withKey(gone.Key))
	if got := r.asPerson("GET", "/api/auth/me", nil); got.status != http.StatusOK {
		t.Errorf("the person is signed out: %d %s", got.status, got.body)
	}
	wrong := func() string {
		t.Helper()
		var is struct {
			Conditions []struct {
				Code string `json:"code"`
			} `json:"conditions"`
		}
		if err := json.Unmarshal(r.asPerson("GET", "/api/status", nil).body, &is); err != nil {
			t.Fatal(err)
		}
		all := []string{}
		for _, c := range is.Conditions {
			all = append(all, c.Code)
		}
		return strings.Join(all, " ")
	}
	if got := wrong(); !strings.Contains(got, "settings_unconfirmed") {
		t.Errorf("after the restore nobody is asked for the settings: %s", got)
	}
	brief := ann.post(wire.NewItem{Path: "/workspace/x", Title: "for a minute", KeepMS: 60_000}).Item.ID
	var sections struct {
		Tag string `json:"tag"`
	}
	if err := json.Unmarshal(r.asPerson("GET", "/api/settings/sections", nil).body, &sections); err != nil {
		t.Fatal(err)
	}
	if got := r.asPerson("POST", "/api/settings/confirm", nil, header{"If-Match", `"` + sections.Tag + `"`}); got.status >= 300 {
		t.Errorf("the settings are not confirmed: %d %s", got.status, got.body)
	}
	if ends := ask[wire.Shown](ann, "GET", itemPath(brief, ""), nil).Item.EndsAt; ends == nil || time.Until(*ends) < 23*time.Hour {
		t.Errorf("once they are confirmed what was there ends at %v, and there is no day to put them right", ends)
	}
	if got := wrong(); strings.Contains(got, "settings_unconfirmed") {
		t.Errorf("it asks once more: %s", got)
	}
	if got := r.asPerson("GET", "/api/auth/security-log", nil); !strings.Contains(string(got.body), "grelot.backups.restore") {
		t.Errorf("the security log does not name the restore: %s", got.body)
	}
}
