package client

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadFacts_noneWithNoFile(t *testing.T) {
	if got := LoadFacts(t.TempDir()); got != (Facts{}) {
		t.Errorf("LoadFacts = %+v, want none", got)
	}
}

func TestSaveFacts_roundTrip(t *testing.T) {
	dir := t.TempDir()
	want := Facts{Version: "v1.2.0"}
	saveFacts(dir, want)
	if got := LoadFacts(dir); got != want {
		t.Errorf("LoadFacts = %+v, want %+v", got, want)
	}
	saveFacts(dir, Facts{Version: "v1.2.1"})
	if got := LoadFacts(dir); got != (Facts{Version: "v1.2.1"}) {
		t.Errorf("LoadFacts after a second save = %+v, want the new facts", got)
	}
}

// A file an earlier client wrote, which carried the server's path root,
// reads as its version alone: the root is fixed now.
func TestLoadFacts_anOlderFileKeepsItsVersion(t *testing.T) {
	for name, c := range map[string]struct {
		content string
		want    Facts
	}{
		"not JSON":         {"{", Facts{}},
		"an old path root": {`{"path_root":"/srv/work","version":"v1.0.0"}`, Facts{Version: "v1.0.0"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(stateDir(dir), "server.json")
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(c.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := LoadFacts(dir); got != c.want {
				t.Errorf("LoadFacts = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestCannotAck(t *testing.T) {
	dir := t.TempDir()
	saveFacts(dir, Facts{Version: "v1.1.0-dev.25"})
	if got := CannotAck(dir, "v1.1.0-dev.24"); got != "" {
		t.Errorf("before a refusal: %q, want nothing", got)
	}
	NoteAck(dir, "v1.1.0-dev.24", true)
	if got := CannotAck(dir, "v1.1.0-dev.24"); !strings.Contains(got, "go install github.com/cplieger/grelot@v1.1.0-dev.25") {
		t.Errorf("after a refusal: %q, want the upgrade line", got)
	}
	t.Run("an upgraded client", func(t *testing.T) {
		if got := CannotAck(dir, "v1.1.0-dev.25"); got != "" {
			t.Errorf("%q, want nothing for another client", got)
		}
	})
	t.Run("a server no longer newer", func(t *testing.T) {
		d := t.TempDir()
		saveFacts(d, Facts{Version: "v1.1.0-dev.25", AckRefused: "v1.1.0-dev.24"})
		f := LoadFacts(d)
		f.Version = "v1.1.0-dev.24"
		saveFacts(d, f)
		if got := CannotAck(d, "v1.1.0-dev.24"); got != "" {
			t.Errorf("%q, want nothing", got)
		}
	})
	NoteAck(dir, "v1.1.0-dev.24", false)
	if got := CannotAck(dir, "v1.1.0-dev.24"); got != "" {
		t.Errorf("after an ack: %q, want nothing", got)
	}
}
