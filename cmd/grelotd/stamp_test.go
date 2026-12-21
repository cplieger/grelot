//go:build linux

package main

import (
	"bytes"
	"strings"
	"testing"
)

// stamp sets main.version as -ldflags -X would, for one test that runs
// before the parallel ones.
func stamp(t *testing.T, v string) {
	t.Helper()
	old := version
	version = v
	t.Cleanup(func() { version = old })
}

func TestRun_usage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
		want string
	}{
		{name: "an unknown command", args: []string{"bogus"}, want: `grelotd: unknown command "bogus"; usage: grelotd [serve|health]` + "\n"},
		{name: "a client verb", args: []string{"inbox"}, want: `grelotd: unknown command "inbox"; usage: grelotd [serve|health]` + "\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var stderr bytes.Buffer
			if code := run(c.args, &stderr); code != 2 {
				t.Errorf("exit %d, want 2", code)
			}
			if got := stderr.String(); got != c.want || strings.Count(got, "\n") != 1 {
				t.Errorf("stderr %q, want %q", got, c.want)
			}
		})
	}
}
