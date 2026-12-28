package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// pushFile is a provider file with one http door whose header reads the
// secret door_token.
func pushFile(name, match string) string {
	return `{"name": "` + name + `", "doors": [` + pushDoor(match) + `]}`
}

func pushDoor(match string) string {
	if match != "" {
		match = `, "match": ` + match
	}
	return `{"name": "push", "transport": "http", "url": "https://receiver.example/notify/{{path .Session}}", "body": "{\"line\": {{json .Line}}}",
		"headers": {"Authorization": "Bearer {{secret \"door_token\"}}"}` + match + `}`
}

// setSecret sets key to value, a blank one included, and unsets key_FILE,
// so an inherited one never reaches a test.
func setSecret(t *testing.T, key, value string) {
	t.Helper()
	unsetEnv(t, key+"_FILE")
	t.Setenv(key, value)
}

// unsetSecret unsets key and key_FILE.
func unsetSecret(t *testing.T, key string) {
	t.Helper()
	unsetEnv(t, key+"_FILE")
	unsetEnv(t, key)
}

func unsetEnv(t *testing.T, name string) {
	t.Helper()
	t.Setenv(name, "")
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
}

// plainSecret is a resolved secret for the tests.
type plainSecret string

func (s plainSecret) Reveal() string { return string(s) }

// envResolver reads a secret from SECRET_<NAME> alone, a stand-in for the
// server's resolver, whose own rules (the _FILE form, the header check)
// internal/push tests.
func envResolver(name string) (Secret, string) {
	key := "SECRET_" + strings.ToUpper(name)
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return nil, "secret " + name + ": " + key + " is not set"
	}
	return plainSecret(v), ""
}

func loadServer(t *testing.T, fsys fstest.MapFS) (*ServerDoors, []*LoadError) {
	t.Helper()
	doors, skipped, err := LoadServerDir(fsys, envResolver)
	if err != nil {
		t.Fatalf("LoadServerDir: %v", err)
	}
	return doors, skipped
}

func skippedNames(skipped []*LoadError) []string {
	var names []string
	for _, le := range skipped {
		names = append(names, le.Provider)
	}
	return names
}

func doorFiles(doors *ServerDoors) []string {
	var names []string
	for _, d := range doors.All() {
		names = append(names, d.File+"/"+d.Door.Name)
	}
	return names
}

func TestLoadServerDir(t *testing.T) {
	setSecret(t, "SECRET_DOOR_TOKEN", "tok-value-1")
	t.Run("only http doors, the full schema decoded, extends unresolved", func(t *testing.T) {
		watcherOnly := `{"name": "watcher", "detect": {"env": ["W_ID"]}, "session": {"env": "W_ID"}, "doors": [{"name": "out", "transport": "stdout"}],
			"hooks": {"stop": {"event": "Stop", "outputs": {"block": {"text": "{{.Reason}}", "exit": 2}}}}}`
		child := `{"name": "child", "extends": "nowhere", "doors": [` + pushDoor("") + `]}`
		mixed := `{"name": "mixed", "doors": [` + pushDoor(`{"host": "other"}`) + `, {"name": "queue", "transport": "exec", "argv": ["notify", "{{.Line}}"]}]}`
		doors, skipped := loadServer(t, files("watcher", watcherOnly, "child", child, "mixed", mixed))
		if len(skipped) != 0 {
			t.Fatalf("skipped = %v, want none", skipped)
		}
		if got, want := doorFiles(doors), []string{"child/push", "mixed/push"}; !slices.Equal(got, want) {
			t.Errorf("doors = %v, want %v", got, want)
		}
	})
	t.Run("rendered with the resolved secret", func(t *testing.T) {
		doors, _ := loadServer(t, files("host", pushFile("host", "")))
		d, ok := doors.For("host", "any-label")
		if !ok {
			t.Fatal("For(host) found no door")
		}
		req, err := d.Door.RenderRequest(&sampleData)
		if err != nil {
			t.Fatalf("RenderRequest: %v", err)
		}
		if req.Header["Authorization"] != "Bearer tok-value-1" {
			t.Error("Authorization is not Bearer and the SECRET_DOOR_TOKEN value")
		}
		if got := doors.Secrets(); !slices.Equal(got, []string{"tok-value-1"}) {
			t.Errorf("Secrets holds %d values, want the one resolved value", len(got))
		}
	})
	t.Run("a symlinked file is loaded", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(t.TempDir(), "mounted")
		if err := os.WriteFile(target, []byte(pushFile("host", "")), 0o600); err != nil {
			t.Fatal(err)
		}
		mustSymlink(t, target, filepath.Join(dir, "host.json"))
		doors, skipped, err := LoadServerDir(os.DirFS(dir), envResolver)
		if err != nil {
			t.Fatalf("LoadServerDir: %v", err)
		}
		if len(skipped) != 0 || !slices.Equal(doorFiles(doors), []string{"host/push"}) {
			t.Errorf("doors %v, skipped %v; want the linked file's door", doorFiles(doors), skipped)
		}
	})
	t.Run("a missing folder holds no doors", func(t *testing.T) {
		doors, skipped, err := LoadServerDir(os.DirFS(filepath.Join(t.TempDir(), "absent")), envResolver)
		if err != nil || len(skipped) != 0 || len(doors.All()) != 0 {
			t.Errorf("got %v doors, skipped %v, err %v; want an empty set", doors.All(), skipped, err)
		}
	})
}

func TestLoadServerDirMatch(t *testing.T) {
	setSecret(t, "SECRET_DOOR_TOKEN", "tok")
	doors, skipped := loadServer(t, files(
		"own", pushFile("own", ""),
		"shared", pushFile("shared", `{"provider": "inner-cli", "host": "container-label"}`),
	))
	if len(skipped) != 0 {
		t.Fatalf("skipped = %v, want none", skipped)
	}
	cases := []struct {
		name, provider, host, want string
	}{
		{"the file's own provider on any host", "own", "laptop", "own"},
		{"another provider on the door's host label", "inner-cli", "container-label", "shared"},
		{"that provider on another host label", "inner-cli", "laptop", ""},
		{"the serving file's own provider", "shared", "container-label", ""},
		{"an unknown provider", "nobody", "container-label", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, ok := doors.For(c.provider, c.host)
			if got := map[bool]string{true: d.File}[ok]; got != c.want {
				t.Errorf("For(%s, %s) = %q, want %q", c.provider, c.host, got, c.want)
			}
		})
	}
}

func TestLoadServerDirConflict(t *testing.T) {
	setSecret(t, "SECRET_DOOR_TOKEN", "tok")
	cases := []struct {
		name         string
		first, later string
		conflict     bool
	}{
		{"same provider, both hosts left out", "", `{"provider": "a-first"}`, true},
		{"same provider, the later host left out", `{"host": "h1"}`, `{"provider": "a-first"}`, true},
		{"same provider, the earlier host left out", "", `{"provider": "a-first", "host": "h1"}`, true},
		{"same provider and host", `{"host": "h1"}`, `{"provider": "a-first", "host": "h1"}`, true},
		{"same provider, different hosts", `{"host": "h1"}`, `{"provider": "a-first", "host": "h2"}`, false},
		{"different providers", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			doors, skipped := loadServer(t, files("a-first", pushFile("a-first", c.first), "b-later", pushFile("b-later", c.later)))
			if !c.conflict {
				if len(skipped) != 0 || len(doors.All()) != 2 {
					t.Errorf("doors %v, skipped %v; want both loaded", doorFiles(doors), skipped)
				}
				return
			}
			if got := doorFiles(doors); !slices.Equal(got, []string{"a-first/push"}) {
				t.Errorf("doors = %v, want only the earlier file's", got)
			}
			if len(skipped) != 1 || skipped[0].Provider != "b-later" || !strings.Contains(skipped[0].Error(), "a-first") {
				t.Errorf("skipped = %v, want b-later naming a-first", skipped)
			}
		})
	}
	t.Run("the first file by name wins", func(t *testing.T) {
		fsys := fstest.MapFS{}
		var later []string
		for i := range 40 {
			name := fmt.Sprintf("p%02d", i)
			fsys[name+".json"] = &fstest.MapFile{Data: []byte(pushFile(name, `{"provider": "shared"}`))}
			if i > 0 {
				later = append(later, name)
			}
		}
		doors, skipped := loadServer(t, fsys)
		if got := doorFiles(doors); !slices.Equal(got, []string{"p00/push"}) {
			t.Errorf("doors = %v, want p00's", got)
		}
		if got := skippedNames(skipped); !slices.Equal(got, later) {
			t.Errorf("skipped = %v, want %v", got, later)
		}
	})
	t.Run("two doors of one file", func(t *testing.T) {
		twice := `{"name": "twin", "doors": [` + pushDoor("") + `, {"name": "again", "transport": "http", "url": "https://receiver.example/x", "body": "{}"}]}`
		doors, skipped := loadServer(t, files("twin", twice))
		if len(doors.All()) != 0 || !slices.Equal(skippedNames(skipped), []string{"twin"}) {
			t.Errorf("doors %v, skipped %v; want twin skipped whole", doorFiles(doors), skipped)
		}
	})
}

func TestLoadServerDirSkips(t *testing.T) {
	setSecret(t, "SECRET_DOOR_TOKEN", "tok-value-1")
	unsetSecret(t, "SECRET_UNSET_TOKEN")
	const value = "tok-value-1"
	badName := strings.Replace(pushFile("bad-name", ""), "door_token", "door-token", 1)
	unset := strings.Replace(pushFile("unset", ""), "door_token", "unset_token", 1)
	longName := strings.Replace(pushFile("long-name", ""), "door_token", strings.Repeat("a", 33), 1)
	cases := []struct {
		name, provider, file, want string
	}{
		{"an unknown key", "broken", `{"name": "broken", "colour": "red", "doors": []}`, "colour"},
		{"a secret name outside [a-z0-9_]+", "bad-name", badName, "headers.Authorization"},
		{"a secret name over 32 characters", "long-name", longName, "1 to 32 characters"},
		{"an unset secret", "unset", unset, "SECRET_UNSET_TOKEN is not set"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			name := c.provider
			doors, skipped := loadServer(t, files(name, c.file, "good", pushFile("good", `{"host": "elsewhere"}`)))
			if got := doorFiles(doors); !slices.Equal(got, []string{"good/push"}) {
				t.Errorf("doors = %v, want only good's", got)
			}
			if len(skipped) != 1 {
				t.Fatalf("skipped = %v, want one", skipped)
			}
			msg := skipped[0].Error()
			if skipped[0].Provider != name || !strings.Contains(msg, c.want) || strings.Contains(msg, value) {
				t.Errorf("skipped = %q, want %s naming %q and no secret value", msg, name, c.want)
			}
		})
	}
}
