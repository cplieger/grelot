//go:build linux

package main

import (
	"bytes"
	"strings"
	"testing"
)

// What holds when nobody sets anything but the key.
func TestReadConfig_defaults(t *testing.T) {
	for name, set := range map[string][3]string{"nothing is set": {}, "only blanks": {"", "  ", " "}} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GRELOT_TOKEN", "sentinel")
			t.Setenv("DATA_DIR", set[0])
			t.Setenv("PLAIN_LISTEN_ADDR", set[1])
			t.Setenv("OPS_LISTEN_ADDR", set[2])
			if c, err := readConfig(); err != nil || c.dir != "/data" || c.plain != ":29252" || c.ops != ":29251" {
				t.Errorf("readConfig() = %s %s %s, %v", c.dir, c.plain, c.ops, err)
			}
		})
	}
}

// "An unknown command is named."
func TestRun_unknown(t *testing.T) {
	for _, args := range [][]string{{"inbox"}, {"health", "now"}} {
		var out, errs bytes.Buffer
		if code := run(args, &out, &errs); code != 2 || out.Len() != 0 || !strings.HasPrefix(errs.String(), `grelotd: there is no command "`+strings.Join(args, " ")+"\"\nusage: grelotd ") {
			t.Errorf("%q ended with %d and %q", args, code, errs.String())
		}
	}
}
