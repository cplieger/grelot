//go:build linux

package push

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cplieger/grelot/internal/provider"
)

// pushFile is a provider file with one http door whose header reads the
// secret door_token.
func pushFile(name, match string) string {
	return "name: " + name + "\ndoors:\n  - name: push\n    layer: 1\n    transport: http\n" +
		"    url: 'https://receiver.example/notify/{{path .Session}}'\n    body: '{\"line\": {{json .Line}}}'\n" +
		"    headers: {Authorization: 'Bearer {{secret \"door_token\"}}'}\n" + match
}

func files(kv ...string) fstest.MapFS {
	m := fstest.MapFS{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]+".yaml"] = &fstest.MapFile{Data: []byte(kv[i+1])}
	}
	return m
}

func loadServer(t *testing.T, fsys fstest.MapFS) (*provider.ServerDoors, []*provider.LoadError) {
	t.Helper()
	doors, skipped, err := provider.LoadServerDir(fsys, EnvSecret)
	if err != nil {
		t.Fatalf("LoadServerDir: %v", err)
	}
	return doors, skipped
}

// setSecret sets key to value, a blank one included, and unsets key_FILE,
// which envx reads in key's place: an inherited one would swap in its
// credential.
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

func TestEnvSecret_refusals(t *testing.T) {
	const value = "tok-value-1"
	unsetSecret(t, "SECRET_UNSET_TOKEN")
	setSecret(t, "SECRET_SPLIT_TOKEN", value+"\r\nX-Injected: 1")
	setSecret(t, "SECRET_DEL_TOKEN", value+"\x7f")
	setSecret(t, "SECRET_BLANK_TOKEN", "")
	cases := []struct {
		name, secret, want string
	}{
		{"an unset secret", "unset_token", "SECRET_UNSET_TOKEN is not set"},
		{"a secret set but blank", "blank_token", "secret SECRET_BLANK_TOKEN: secret is blank"},
		{"a secret with a line break", "split_token", "SECRET_SPLIT_TOKEN holds a character a header value cannot carry"},
		{"a secret with a DEL byte", "del_token", "SECRET_DEL_TOKEN holds a character a header value cannot carry"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			file := strings.Replace(pushFile("host", ""), "door_token", c.secret, 1)
			doors, skipped := loadServer(t, files("host", file))
			if len(doors.All()) != 0 || len(skipped) != 1 {
				t.Fatalf("doors %d, skipped %v; want host skipped", len(doors.All()), skipped)
			}
			msg := skipped[0].Error()
			if !strings.Contains(msg, c.want) || strings.Contains(msg, value) {
				t.Errorf("skipped = %q, want %q and no secret value", msg, c.want)
			}
		})
	}
	t.Run("a name no variable can complete is refused without a panic", func(t *testing.T) {
		long := strings.Repeat("a", 33)
		value, problem := EnvSecret(long)
		if value != nil || !strings.Contains(problem, "1 to 32 bytes") || strings.Contains(problem, long) {
			t.Errorf("EnvSecret(33 bytes) = %v, %q; want KeyOf's refusal without the name", value, problem)
		}
	})
}

func TestEnvSecret_resolves(t *testing.T) {
	const value = "tok-value-1"
	t.Run("a 32-byte name loads and resolves", func(t *testing.T) {
		long := strings.Repeat("a", 32)
		setSecret(t, "SECRET_"+strings.ToUpper(long), value)
		file := strings.Replace(pushFile("host", ""), "door_token", long, 1)
		doors, skipped := loadServer(t, files("host", file))
		if len(skipped) != 0 || !slices.Equal(doors.Secrets(), []string{value}) {
			t.Errorf("%d secrets, skipped %v; want the value", len(doors.Secrets()), skipped)
		}
	})
	t.Run("a set secret resolves", func(t *testing.T) {
		setSecret(t, "SECRET_DOOR_TOKEN", value)
		doors, skipped := loadServer(t, files("host", pushFile("host", "")))
		if len(skipped) != 0 || !slices.Equal(doors.Secrets(), []string{value}) {
			t.Errorf("%d secrets, skipped %v; want the value", len(doors.Secrets()), skipped)
		}
	})
}

func TestEnvSecret_file(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cases := []struct {
		name, path, want string
	}{
		{"read from the _FILE path", write("token", "file-value\n"), ""},
		{"a blank file", write("blank", " \n"), "secret file is blank"},
		{"a blank path", "", "is set but blank"},
		{"a path with a .. component", dir + "/../" + filepath.Base(dir) + "/token", "must be clean"},
		{"a file that is not there", filepath.Join(dir, "absent"), "could not be read"},
		{"the secret itself set as the path", "file-value", "could not be read"},
		{"a directory", dir, "not a regular file"},
		{"a file over 1 MiB", write("big", "file-value"+strings.Repeat("x", 1<<20)), "1048576 byte limit"},
		{"a file with a line break inside", write("split", "file-value\r\nX-Injected: 1\n"), "SECRET_DOOR_TOKEN_FILE names a file holding a character a header value cannot carry"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("SECRET_DOOR_TOKEN", "env-value")
			t.Setenv("SECRET_DOOR_TOKEN_FILE", c.path)
			doors, skipped := loadServer(t, files("host", pushFile("host", "")))
			if c.want == "" {
				if len(skipped) != 0 || !slices.Equal(doors.Secrets(), []string{"file-value"}) {
					t.Errorf("%d secrets, skipped %v; want the file's value", len(doors.Secrets()), skipped)
				}
				return
			}
			if len(skipped) != 1 {
				t.Fatalf("skipped = %v, want one", skipped)
			}
			msg := skipped[0].Error()
			if !strings.Contains(msg, "SECRET_DOOR_TOKEN_FILE") || !strings.Contains(msg, c.want) ||
				strings.Contains(msg, "file-value") || strings.Contains(msg, dir) {
				t.Errorf("skipped = %q, want the _FILE key and %q, no value and no path", msg, c.want)
			}
		})
	}
	t.Run("the _FILE path decides beside a blank variable", func(t *testing.T) {
		t.Setenv("SECRET_DOOR_TOKEN", "")
		t.Setenv("SECRET_DOOR_TOKEN_FILE", write("beside", "file-value\n"))
		doors, skipped := loadServer(t, files("host", pushFile("host", "")))
		if len(skipped) != 0 || !slices.Equal(doors.Secrets(), []string{"file-value"}) {
			t.Errorf("%d secrets, skipped %v; want the file's value", len(doors.Secrets()), skipped)
		}
	})
}
