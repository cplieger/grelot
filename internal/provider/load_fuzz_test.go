package provider

import (
	"errors"
	"regexp"
	"testing"
)

var envRef = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`)

// FuzzLoad_refusesOrValid checks that every input is either refused with a
// LoadError or yields a file named as asked, with no environment reference
// left in its notes.
func FuzzLoad_refusesOrValid(f *testing.F) {
	f.Add([]byte(full))
	f.Add([]byte(`{"name": "example", "notes": "${HOME}"}`))
	f.Add([]byte(`{"name": "example"} {}`))
	f.Add([]byte(`{"name": "example", "doors": [{"name": "aa", "transport": "exit", "hold": "1s"}]}`))
	f.Add([]byte(`{"name": "example", "hooks": {"prompt": {"event": "P", "signal": "(?P<line>x)"}}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		p, err := Load("example", data)
		if err != nil {
			if _, ok := errors.AsType[*LoadError](err); !ok {
				t.Fatalf("error %T is not a LoadError: %v", err, err)
			}
			return
		}
		if p.Name != "example" {
			t.Fatalf("accepted a file named %q", p.Name)
		}
		if envRef.MatchString(p.Notes) || envRef.MatchString(p.Session.Env) {
			t.Fatalf("accepted an environment reference: notes %q", p.Notes)
		}
	})
}
