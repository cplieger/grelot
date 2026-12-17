package secretwarn

import (
	"strings"
	"testing"

	"github.com/cplieger/go/secretscan"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// key is a generic API key as gitleaks' generic-api-key rule finds it.
const key = `api_key = "Xk9vP2mQ7rT4wZ1bN8cL5dF3"` // gitleaks:allow

// importLine is the line allowlist's import statement, which silences a
// key on an unterminated final line when the whole body is matched.
const importLine = "import { client } from 'lib'"

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		name, subject, body string
		want                string
	}{
		{"a clean post", "status", "the build is green", ""},
		{"the body", "status", key, "generic-api-key"},
		{"the subject", key, "the build is green", "generic-api-key"},
		{"the final line behind an import, no final newline", "status", importLine + "\n" + key, "generic-api-key"},
		{"the final line behind an import, with a final newline", "status", importLine + "\n" + key + "\n", "generic-api-key"},
		{"the final line behind an import, with CRLF", "status", importLine + "\r\n" + key + "\r\n", "generic-api-key"},
		{"the final line behind an import, with a bare CR", "status", importLine + "\r" + key, "generic-api-key"},
		{"the subject's final line behind an import", importLine + "\n" + key, "the build is green", "generic-api-key"},
		{"a one-line import and key", "status", importLine + " " + key, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			rule, ok := Match(c.subject, c.body)
			if rule != c.want || ok != (c.want != "") {
				t.Errorf("Match = %q, %v; want %q", rule, ok, c.want)
			}
		})
	}
}

// The case above needs the recheck: matched whole, the body is clear.
func TestMatch_theRecheckIsWhatFindsTheFinalLine(t *testing.T) {
	if r, ok := secretscan.Match(importLine + "\n" + key); ok {
		t.Fatalf("secretscan.Match of the whole body = %q: the case no longer needs the recheck, pick another", r)
	}
}

// The subject's rule is the author's answer when both match.
func TestMatch_theSubjectsRuleWins(t *testing.T) {
	pat := "ghp_" + "0123456789abcdefghijABCDEFGHIJ012345" // gitleaks:allow
	if r, _ := Match(pat, key); r != "github-pat" {
		t.Errorf("Match = %q, want the subject's github-pat", r)
	}
}

// A post body the server takes is never longer than Match judges whole.
func TestMaxInput_isThePostBodyBound(t *testing.T) {
	if wire.MaxPostBytes != secretscan.MaxInput || secretscan.MaxInput != 64<<10 {
		t.Errorf("wire.MaxPostBytes %d, secretscan.MaxInput %d, want both 64 KiB", wire.MaxPostBytes, secretscan.MaxInput)
	}
}

// Match answers a rule exactly when it matches, and finds a key on a
// text's final line whatever line ending precedes it.
func FuzzMatch(f *testing.F) {
	for _, s := range []string{"the build is green", key, importLine + "\n" + key, importLine + "\r\n" + key + "\r\n", importLine + "\r" + key} {
		f.Add("status", s)
		f.Add(s, "")
	}
	f.Fuzz(func(t *testing.T, subject, body string) {
		if len(subject) > secretscan.MaxInput || len(body) > secretscan.MaxInput {
			t.Skip()
		}
		rule, ok := Match(subject, body)
		if ok != (rule != "") {
			t.Fatalf("Match = %q, %v", rule, ok)
		}
		for _, s := range []string{subject, body} {
			lines := strings.FieldsFunc(s, func(r rune) bool { return r == '\r' || r == '\n' })
			if len(lines) == 0 {
				continue
			}
			if _, hit := secretscan.Match(lines[len(lines)-1]); hit && !ok {
				t.Fatalf("Match(%q, %q) is clear, but its final line matches", subject, body)
			}
		}
	})
}
