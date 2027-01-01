//go:build linux

package main_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// manual is the page that the program prints as its help.
func manual(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../internal/cli/manual.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// "grelot help prints the manual as it stands. Every command and option in it is there."
func TestHelp_everythingIsThere(t *testing.T) {
	t.Parallel()
	_, ann, _, _, _ := cast(t)
	text := manual(t)
	if got := ann.ok("", "help").out; got != text {
		t.Errorf("grelot help prints %d bytes, and the manual has %d", len(got), len(text))
	}
	if n := len(strings.Fields(text)); n > 2300 { // every agent reads all of it
		t.Errorf("the manual has %d words", n)
	}
	ann.run("", "provider").ends(2).says("usage: grelot provider check <file>")
	seen := 0
	for _, m := range regexp.MustCompile("`grelot ([a-z]+)([^`]*)`").FindAllStringSubmatch(text, -1) {
		command, rest := m[1], m[2]
		seen++
		for _, option := range regexp.MustCompile(`--[a-z]+(=[^\]\s]+)?`).FindAllString(rest, -1) {
			known(t, ann, command, option)
		}
	}
	if seen < 20 {
		t.Fatalf("the manual names %d commands", seen)
	}
	options := regexp.MustCompile("(?m)^\\| `(--[^`]+)`").FindAllStringSubmatch(text, -1)
	if len(options) != 11 {
		t.Fatalf("the manual has a table of %d options", len(options))
	}
	for _, o := range options {
		if !strings.HasPrefix(o[1], "--in=") { // only with change
			known(t, ann, "post", o[1])
		}
		known(t, ann, "change", o[1])
	}
	for command, all := range map[string][]string{"change": {"--title", "--file"}, "reply": {"--file", "--choice=yes"}, "post": {"--file", "--desc"}} {
		for _, o := range all {
			known(t, ann, command, o)
		}
	}
	ann.run("", "post", "--no-such").ends(2).says("post takes no option --no-such")
	ann.run("", "no-such").ends(2).says("there is no such command")
	ann.run("").ends(2).says("`grelot help`")
}

// known fails unless a command takes an option as it stands. What it is given beside that is too much, so that it does
// nothing.
func known(t *testing.T, a agent, command, option string) {
	t.Helper()
	r := a.run("", command, option, "a", "word", "too", "many").ends(2)
	if !strings.Contains(r.err, "one word too many") {
		t.Errorf("grelot %s %s: %s", command, option, r.err)
	}
}

// "--json on all of them": one value, and nothing beside it.
func TestJSON(t *testing.T) {
	t.Parallel()
	_, ann, eve, _, _ := cast(t)
	id := eve.post("@ann", "a title", "a text")
	for _, args := range [][]string{
		{"register", "ann"},
		{"set", "--desc", "x"},
		{"who"},
		{"inbox"},
		{"inbox", "--again"},
		{"show", id},
		{"show", "mine"},
		{"show", "/workspace/x"},
		{"follow", "/workspace/x"},
		{"follow", "/workspace/x", "--stop"},
		{"version"},
		{"help"},
	} {
		var v map[string]any
		r := ann.ok("", append(args, "--json")...)
		if err := json.Unmarshal([]byte(r.out), &v); err != nil || len(v) == 0 {
			t.Errorf("%s: %v\n%s", r.what, err, r.out)
		}
	}
	for _, args := range [][]string{{"post", "@eve", "t", "--desc", "no change"}, {"reply", id}} {
		var v struct {
			Item struct {
				ID int `json:"id"`
			} `json:"item"`
		}
		if r := ann.ok("text", append([]string{"--json"}, args...)...); json.Unmarshal([]byte(r.out), &v) != nil || v.Item.ID == 0 {
			t.Errorf("%s: %s", r.what, r.out)
		}
	}
	var no struct {
		Code string `json:"code"`
	}
	if r := ann.run("", "show", "999", "--json").ends(1); json.Unmarshal([]byte(r.out), &no) != nil || no.Code != "no_item" {
		t.Errorf("a refusal as JSON: %s", r.out)
	}
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "<html>"+r.Header.Get("Authorization")+"</html>", http.StatusForbidden)
	}))
	t.Cleanup(page.Close)
	behind := ann.in(ann.dir)
	behind.home = t.TempDir()
	behind.settings(map[string]any{"server": page.URL, "key": theKey})
	for want, r := range map[string]result{
		"no grelot server (403)": behind.run("", "who", "--json").ends(1),
		"name the place":         ann.run("", "post", "--json").ends(2),
		"takes no option --asks": ann.run("", "--json", "post", "--asks").ends(2),
	} {
		var said struct{ Code, Message string }
		if err := json.Unmarshal([]byte(r.out), &said); err != nil || said.Code == "" || !strings.Contains(said.Message, want) || r.err != "" || strings.Contains(r.out, theKey) {
			t.Errorf("%s says\n%s%swant %s as JSON: %v", r.what, r.out, r.err, want, err)
		}
	}
	if n := len(strings.Split(strings.TrimSpace(ann.ok("", "inbox", "--json").out), "\n")); n != 1 {
		t.Errorf("an answer has %d lines", n)
	}
}

func TestSettings(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	ann := s.on("", "s-ann")
	ann.settings(map[string]any{"server": ann.server, "key": "wrong"})
	ann.run("", "who").ends(1).says("the server does not know this key", "Ask the user", "config.json").silent("wrong")
	ann.settings(map[string]any{"server": "http://127.0.0.1:1", "key": theKey})
	ann.run("", "who").ends(1).says("the server http://127.0.0.1:1 cannot be reached: connection refused").silent(theKey)
	ann.settings(map[string]any{"server": ann.server, "tokn": theKey})
	ann.run("", "who").ends(1).says("tokn is no field").silent(theKey)
	ann.settings(map[string]any{"server": ann.server})
	ann.run("", "register", "ann").ends(1).says("key is missing", "ask the user to make one for this machine")
	ann.settings(map[string]any{"server": ann.server, "key": ann.key, "provider": "kiro-cli"})
	ann.run("", "who").ends(1).says("provider kiro-cli keeps its session id in KIRO_SESSION_ID")
	ann.run("", "--provider=claude-code", "register", "ann", "--desc", "x").ends(0).says("@ann on ", "without --provider=claude-code")
	ann.settings(map[string]any{"server": ann.server, "key": ann.key})
	ann.with("CLAUDE_CODE_SESSION_ID", "").run("", "who").ends(1).says("CLAUDE_CODE_SESSION_ID")
	ann.ok("", "version").says("grelot client v9.8.7", "grelot server v9.8.7")
	ann.ok("", "update").says("there is nothing to do")

	file := ann.home + "/.config/grelot/config.json"
	if err := os.Rename(file, strings.TrimSuffix(file, "json")+"yaml"); err != nil {
		t.Fatal(err)
	}
	ann.run("", "who").ends(1).says("config.yaml is of version 1", `{"server": "https://<host>", "key": "<key>"}`)
}

// The files that the documents show are ones that the program takes.
func TestDocuments_files(t *testing.T) {
	t.Parallel()
	ann := start(t, "", "").on("", "s-ann")
	examples := func(page, with string) (all []string) {
		b, err := os.ReadFile("../../docs/" + page)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile("(?s)```json\n(.*?)```").FindAllStringSubmatch(string(b), -1) {
			if strings.Contains(m[1], with) {
				all = append(all, m[1])
			}
		}
		if len(all) == 0 {
			t.Fatalf("docs/%s shows no such file", page)
		}
		return all
	}
	for _, file := range examples("client.md", `"server"`) {
		ann.settings(json.RawMessage(strings.ReplaceAll(file, "https://grelot.example.com:29250", ann.server)))
		ann.run("", "who").ends(1).silent("client config")
	}
	for _, file := range examples("providers.md", `"mytool"`) {
		name := filepath.Join(t.TempDir(), "mytool.json")
		if err := os.WriteFile(name, []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
		ann.ok("", "provider", "check", name)
	}
}

// set saves a section of the settings with the key of a machine.
func (s *server) set(section, value string) {
	s.t.Helper()
	call := func(method, tag, body string) []byte {
		r, err := http.NewRequestWithContext(s.t.Context(), method, s.url().String()+"/api/settings/"+section, strings.NewReader(body))
		if err != nil {
			s.t.Fatal(err)
		}
		for name, v := range map[string]string{"Authorization": "Bearer " + s.key("a script"), "Grelot-Session": "script:1", "Content-Type": "application/json", "If-Match": tag} {
			if v != "" && (method == http.MethodPut || name != "Content-Type") {
				r.Header.Set(name, v)
			}
		}
		resp, err := s.web.RoundTrip(r)
		if err != nil {
			s.t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			s.t.Fatalf("%s %s: %d %s, %v", method, section, resp.StatusCode, b, err)
		}
		return b
	}
	var is struct {
		Tag string `json:"tag"`
	}
	if err := json.Unmarshal(call(http.MethodGet, "", ""), &is); err != nil {
		s.t.Fatal(err)
	}
	call(http.MethodPut, `"`+is.Tag+`"`, `{"value":`+value+`}`)
}

// The numbers of the manual are settings, and `grelot version` says those of the server.
func TestVersion_howLongThingsStay(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	ann := s.on("", "s-ann")
	ann.ok("", "version").says("There a message stays for 3 days after its last word, one to everyone for 7 days, finished work for 14 days and its line for 365 days, an older version for 30 days, and a name for 24 hours without a sign of its agent. One that has ended can come back for 3 days.")
	s.set("keeping", `{"message_days": 9, "everyone_days": 9, "work_days": 99, "record_days": null, "version_days": 99, "name_hours": 99, "name_waits_days": 30}`)
	ann.ok("", "version").says("a message stays for 9 days", "its line for ever", "can come back for 30 days")
	if got := ann.ok("", "version", "--json").out; !strings.Contains(got, `"message_days":9`) {
		t.Errorf("as JSON it says %s", got)
	}
}

// "The program takes it from the server's first answer", and one that knows nothing of it goes on as before.
func TestPaths_root(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	home := t.TempDir()
	mine := clone(t, home+"/x", "git@github.com:acme/x.git")
	early := s.on("", "s-early")
	early.ok("", "who") // it has heard of /workspace
	s.set("paths", `{"root": "/git"}`)
	ann := s.on(home, "s-ann").in(mine)
	ann.run("", "me").silent("/workspace/")
	ann.run("", "show", "mine").says("--paths='/git/<repository>'")
	ann.register("ann", ".")
	ann.ok("", "who", "@ann").says("works at: /git/x")
	ann.ok("text", "post", ".", "a title", "--desc=no change").says("at /git/x")
	early.ok("", "who").silent("/workspace")
	early.in(clone(t, early.home+"/y", "git@github.com:acme/y.git")).register("early", ".").ok("", "who", "@early").says("works at: /git/y")

	old := start(t, "", "")
	silent := old.through(inFront(t, old, func(_ *front, w http.ResponseWriter, r *http.Request, pass http.Handler) { pass.ServeHTTP(w, r) }).addr, "silent")
	silent.in(clone(t, silent.home+"/z", "git@github.com:acme/z.git")).ok("", "set", "--paths=.").says("works at: /workspace/z")
}
