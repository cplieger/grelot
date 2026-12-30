//go:build linux

package server

import (
	"encoding/base64"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

const words = "nothing to see here but words about the token of nobody\n"

// made are made-up keys of the usual kinds, put together here so that no scan of this file takes them for real ones.
var made = map[string]string{
	"github-pat":            "ghp_" + "sentinel0123456789abcdefghijABCDEFGH",
	"github-fine-grained":   "github_pat_" + "sentinel0123456789abc_" + strings.Repeat("sentinel0Aa", 5) + "senti",
	"slack-bot-token":       "xoxb-" + "123456789012-1234567890123-" + "sentinelAbCdEfGh01234567",
	"private-key":           "-----BEGIN " + "RSA PRIVATE KEY-----\n" + strings.Repeat("sentinelsentinel0123456789abcdefABCDEFsentinelSENTINEL01234567AB\n", 12) + "-----END RSA PRIVATE KEY-----",
	"jwt":                   "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"sentinel","name":"nobody"}`)) + ".c2VudGluZWxzZW50aW5lbHNlbnRpbmVsc2VudGluZWw",
	"a password in a line":  "DB_PASSWORD=" + "sentinel-9fK2mQ7xW4tZ8v",
	"a token of a settings": `"token": "` + `sentinelQ7xW4tZ8vR3nB6yH1jL5pD0s"`,
}

// "The answer of the call names the kind and the line", wherever in a text it stands and however long that is.
func TestLooksSecret(t *testing.T) {
	t.Parallel()
	looks := func(name string, before int, after string) {
		t.Helper()
		kind, line, found := looksSecret(strings.Repeat(words, before) + made[name] + after)
		if !found || line != before+1 || kind == "" {
			t.Errorf("%s behind %d lines, before %.10q: found %t, a %s on line %d", name, before, after, found, kind, line)
		}
	}
	for name := range made {
		for _, before := range []int{0, 1, 7} {
			for _, after := range []string{"", "\n", " for all of it\n" + strings.Repeat(words, 9)} {
				looks(name, before, after)
			}
		}
	}
	for _, before := range []int{1160, 1180, 2500} { // on both sides of where the first piece ends, and far behind it
		looks("private-key", before, "\n"+words)
	}
}

// One long line has no place where it could be cut without harm. A key in it is found wherever it stands.
func TestLooksSecret_oneLine(t *testing.T) {
	t.Parallel()
	for _, before := range []int{pieceMost - pieceBoth - 20, pieceMost - pieceBoth, pieceMost - 20, pieceMost, 2 * pieceMost} {
		text := strings.Repeat("ab cd ", before/6+1)[:before] + " " + made["github-pat"] + " " + strings.Repeat("ab cd ", 5000)
		if kind, line, found := looksSecret(text); !found || line != 1 || kind != "github-pat" {
			t.Errorf("behind %d letters: found %t, a %s on line %d", before, found, kind, line)
		}
	}
}

// "A false warning costs trust": what an agent writes every day and only looks like a key.
func TestLooksSecret_onlyLooksLikeIt(t *testing.T) {
	t.Parallel()
	random := rand.NewChaCha8([32]byte{1})
	hex := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = "0123456789abcdef"[random.Uint64()%16]
		}
		return string(b)
	}
	picture := make([]byte, 60_000)
	_, _ = random.Read(picture)
	uuid := func() string { return hex(8) + "-" + hex(4) + "-4" + hex(3) + "-a" + hex(3) + "-" + hex(12) }
	for name, text := range map[string]func() string{
		"a commit":             func() string { return "The repair is in " + hex(40) + ", on the branch of the token refresh." },
		"a line of git log":    func() string { return "commit " + hex(40) + "\nAuthor: somebody" },
		"a digest of an image": func() string { return "ghcr.io/cplieger/grelot@sha256:" + hex(64) },
		"a line of sha256sum":  func() string { return hex(64) + "  secrets.tar.gz" },
		"a session":            func() string { return "claude-code:" + uuid() + " has the token file open" },
		"a UUID":               func() string { return "The session is " + uuid() + "." },
		"a path":               func() string { return "the token file: /home/somebody/.config/grelot/token, and key = /data/key/key" },
		"a path of Windows":    func() string { return `C:\Users\somebody\.config\grelot\config.json holds the token` },
		"a link": func() string {
			return "https://github.com/cplieger/grelot/blob/" + hex(40) + "/internal/server/key.go#L12"
		},
		"a picture": func() string { return "![](data:image/png;base64," + base64.StdEncoding.EncodeToString(picture) + ")" },
	} {
		for range 10 {
			if kind, line, found := looksSecret(text()); found {
				t.Errorf("%s: it is taken for a %s on line %d", name, kind, line)
				break
			}
		}
	}
}

// "Not for what the user writes: they are asked nothing." An item in a tree that came with a new one is named by its own number.
func TestCaller_secret(t *testing.T) {
	t.Parallel()
	all := []written{{field: "title", text: "a title"}, {field: "text", text: "a text"}, {field: "inside[1].text", text: "one\n" + made["github-pat"], part: "two", of: wire.KindWork, state: wire.StateDropped}}
	user, agent := &caller{as: store.Agent{ID: rule.User}}, &caller{as: store.Agent{ID: 7}}
	p := &store.Posted{Item: store.Item{ID: 3}, Numbers: map[string]int64{"one": 4, "two": 5}}
	if s := user.secret(all...).warning(p); s != nil {
		t.Errorf("the user is warned of %+v", s)
	}
	if s := agent.secret(all...).warning(p); s == nil || s.Kind != "github-pat" || s.Field != "inside[1].text" || s.Line != 2 || s.Item != 5 || s.Of != wire.KindWork || s.State != wire.StateDropped {
		t.Errorf("an agent is warned of %+v", s)
	}
}
