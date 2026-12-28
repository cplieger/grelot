package client

import (
	"errors"
	"strings"
	"testing"

	"github.com/cplieger/grelot/internal/provider"
)

func chooseSet(t *testing.T) *provider.Set {
	t.Helper()
	return providerSet(t,
		"alpha", `{"name": "alpha", "detect": {"env": ["ALPHA_ID"]}, "session": {"env": "ALPHA_ID"}}`,
		"beta", `{"name": "beta", "detect": {"env": ["BETA_ID"]}, "session": {"env": "BETA_ID"}}`,
		"silent", `{"name": "silent", "detect": {"env": ["SILENT_HOME"]}}`,
		"broken", `{"name": "broken", "colour": "red"}`)
}

func TestChoose(t *testing.T) {
	set := chooseSet(t)
	cases := []struct {
		name, flag, config string
		lookup             func(string) (string, bool)
		want               string
	}{
		{"detection", "", "", env("ALPHA_ID", "a1"), "alpha"},
		{"the config's provider wins over detection", "", "beta", env("ALPHA_ID", "a1"), "beta"},
		{"the flag wins over the config", "alpha", "beta", env("BETA_ID", "b1"), "alpha"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, err := Choose(set, c.flag, c.config, Shell{Lookup: c.lookup})
			if err != nil {
				t.Fatalf("Choose: %v", err)
			}
			if p.Name != c.want {
				t.Errorf("Choose = %s, want %s", p.Name, c.want)
			}
		})
	}
}

func TestChoose_noMatchIsTheDetectLine(t *testing.T) {
	_, err := Choose(chooseSet(t), "", "", Shell{Lookup: env("ALPHA_ID", "a", "BETA_ID", "b")})
	if _, ok := errors.AsType[*provider.DetectError](err); !ok {
		t.Fatalf("err = %v, want a *provider.DetectError", err)
	}
	for _, want := range []string{"matched alpha, beta", "provider broken invalid", "--provider <name>", `"provider": "<name>"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want it to name %q", err, want)
		}
	}
}

func TestSession(t *testing.T) {
	set := chooseSet(t)
	alpha, _ := set.Get("alpha")
	silent, _ := set.Get("silent")
	got, err := Session(alpha, env("ALPHA_ID", "s-1"))
	if err != nil || got != "alpha:s-1" {
		t.Errorf("Session(alpha) = %q, %v; want alpha:s-1", got, err)
	}
	for name, c := range map[string]struct {
		p      *provider.Provider
		lookup func(string) (string, bool)
	}{
		"unset variable":      {alpha, env()},
		"empty variable":      {alpha, env("ALPHA_ID", "")},
		"no session variable": {silent, env("SILENT_HOME", "/h")},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Session(c.p, c.lookup)
			var ns *provider.NoSessionError
			if got != "" || !errors.As(err, &ns) {
				t.Errorf("Session = %q, %v; want no session and a *provider.NoSessionError", got, err)
			}
		})
	}
}
