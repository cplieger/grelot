//go:build linux

package main_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

// "grelot help prints the manual as it stands. Every command and option in it is either
// there or named in a list of what comes."
func TestHelp_everythingIsThereOrComes(t *testing.T) {
	t.Parallel()
	_, ann, _, _, _ := cast(t)
	text := manual(t)
	if got := ann.ok("", "help").out; got != text {
		t.Errorf("grelot help prints %d bytes, and the manual has %d", len(got), len(text))
	}
	later := []string{"take", "give", "done"}
	seen := 0
	for _, m := range regexp.MustCompile("`grelot ([a-z]+)([^`]*)`").FindAllStringSubmatch(text, -1) {
		command, rest := m[1], m[2]
		seen++
		if slices.Contains(later, command) {
			ann.run("", command).ends(2).says("this version of grelot does not have `" + command + "` yet")
			continue
		}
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
	ann.run("", "no-such").ends(2).says("there is no command no-such")
	ann.run("").ends(2).says("`grelot help`")
}

// known fails unless a command takes an option as it stands, or says that it comes later. What
// it is given beside that is too much, so that it does nothing.
func known(t *testing.T, a agent, command, option string) {
	t.Helper()
	r := a.run("", command, option, "a", "word", "too", "many").ends(2)
	name, _, _ := strings.Cut(option, "=")
	if !strings.Contains(r.err, "one word too many") && !strings.Contains(r.err, "does not have "+name+" with `"+command+"` yet") {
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
	behind.settings(map[string]any{"server": page.URL, "token": theKey})
	for want, r := range map[string]result{
		"no grelot server (403)": behind.run("", "who", "--json").ends(1),
		"name the place":         ann.run("", "post", "--json").ends(2),
		"does not have `take`":   ann.run("", "--json", "take").ends(2),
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
	ann.settings(map[string]any{"server": ann.server, "token": "wrong"})
	ann.run("", "who").ends(1).says("the server does not take this key", "config.json").silent("wrong")
	ann.settings(map[string]any{"server": "http://127.0.0.1:1", "token": theKey})
	ann.run("", "who").ends(1).says("the server http://127.0.0.1:1 cannot be reached: connection refused").silent(theKey)
	ann.settings(map[string]any{"server": ann.server, "tokn": theKey})
	ann.run("", "who").ends(1).says("tokn is no field").silent(theKey)
	ann.settings(map[string]any{"server": ann.server, "token": theKey, "provider": "kiro-cli"})
	ann.run("", "who").ends(1).says("provider kiro-cli keeps its session id in KIRO_SESSION_ID")
	ann.ok("", "--provider=claude-code", "register", "ann", "--desc", "x").says("@ann on ")
	ann.settings(map[string]any{"server": ann.server, "token": theKey})
	ann.with("CLAUDE_CODE_SESSION_ID", "").run("", "who").ends(1).says("CLAUDE_CODE_SESSION_ID")
	ann.ok("", "version").says("grelot client v9.8.7", "grelot server v9.8.7")
	ann.ok("", "update").says("there is nothing to do")

	file := ann.home + "/.config/grelot/config.json"
	if err := os.Rename(file, strings.TrimSuffix(file, "json")+"yaml"); err != nil {
		t.Fatal(err)
	}
	ann.run("", "who").ends(1).says("config.yaml is of version 1", `{"server": "https://<host>", "token": "<key>"}`)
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
		ann.settings(json.RawMessage(strings.ReplaceAll(file, "https://grelot.example.com", ann.server)))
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
