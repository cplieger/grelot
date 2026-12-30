package client

import (
	"encoding/binary"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestLoadConfig_full(t *testing.T) {
	dir := writeConfig(t, `{"server": "https://grelot.example.com/", "token": "  test-token  ", "provider": "alpha", "repos": {"git@GitLab.Example.com:team/docs.git": "team-docs", "https://github.com/owner/tool": "tool-fork"}, "machine": "laptop"}`, 0o600)
	cfg, err := LoadConfig(dir, env(), hostname)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Server != "https://grelot.example.com" {
		t.Errorf("Server = %q, want the URL with no trailing slash", cfg.Server)
	}
	if cfg.Token != "test-token" {
		t.Errorf("Token = %q, want it trimmed", cfg.Token)
	}
	if cfg.Machine != "laptop" || cfg.Provider != "alpha" {
		t.Errorf("Machine, Provider = %q, %q; want laptop, alpha", cfg.Machine, cfg.Provider)
	}
	want := map[string]string{"gitlab.example.com/team/docs": "team-docs", "github.com/owner/tool": "tool-fork"}
	if !maps.Equal(cfg.Repos, want) {
		t.Errorf("Repos = %v, want each key normalized: %v", cfg.Repos, want)
	}
}

// The server trims only ASCII spaces and tabs from its token, so a config
// token ending in another space must reach the header with it.
func TestLoadConfig_tokenKeepsANonASCIISpace(t *testing.T) {
	dir := writeConfig(t, `{"server": "https://g.example", "token": "test-token\u00a0"}`, 0o600)
	cfg, err := LoadConfig(dir, env(), hostname)
	if err != nil || cfg.Token != "test-token\u00a0" {
		t.Errorf("LoadConfig = %+v, %v; want token test-token followed by U+00A0", cfg, err)
	}
}

// A config.json in UTF-16 with its byte order mark, as Windows PowerShell
// 5.1 writes one, reads as its UTF-8 text.
func TestLoadConfig_readsUTF16(t *testing.T) {
	for name, order := range map[string]binary.AppendByteOrder{"little-endian": binary.LittleEndian, "big-endian": binary.BigEndian} {
		t.Run(name, func(t *testing.T) {
			data := order.AppendUint16(nil, 0xfeff)
			for _, u := range utf16.Encode([]rune(`{"server": "https://grelot.example.com", "token": "test-token"}`)) {
				data = order.AppendUint16(data, u)
			}
			cfg, err := LoadConfig(writeConfig(t, string(data), 0o600), env(), hostname)
			if err != nil || cfg.Server != "https://grelot.example.com" || cfg.Token != "test-token" {
				t.Errorf("LoadConfig = %+v, %v; want the server and token", cfg, err)
			}
		})
	}
}

func TestLoadConfig_machineDefaultsToHostname(t *testing.T) {
	dir := writeConfig(t, `{"server": "http://127.0.0.1:9737", "token": "test-token"}`, 0o600)
	cfg, err := LoadConfig(dir, env(), func() (string, error) { return "box", nil })
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Machine != "box" {
		t.Errorf("Machine = %q, want the hostname box", cfg.Machine)
	}
}

func TestLoadConfig_tokenFile(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Run("wins over the config's token", func(t *testing.T) {
		dir := writeConfig(t, `{"server": "https://g.example", "token": "config-token"}`, 0o600)
		cfg, err := LoadConfig(dir, env(EnvTokenFile, tokenFile), hostname)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if cfg.Token != "file-token" {
			t.Errorf("Token = %q, want file-token", cfg.Token)
		}
	})
	t.Run("alone", func(t *testing.T) {
		dir := writeConfig(t, `{"server": "https://g.example"}`, 0o600)
		cfg, err := LoadConfig(dir, env(EnvTokenFile, tokenFile), hostname)
		if err != nil || cfg.Token != "file-token" {
			t.Errorf("LoadConfig = %+v, %v; want token file-token", cfg, err)
		}
	})
	t.Run("drops the spaces and tabs net/http drops", func(t *testing.T) {
		padded := filepath.Join(t.TempDir(), "padded")
		if err := os.WriteFile(padded, []byte("  file-token \n"), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := writeConfig(t, `{"server": "https://g.example"}`, 0o600)
		cfg, err := LoadConfig(dir, env(EnvTokenFile, padded), hostname)
		if err != nil || cfg.Token != "file-token" {
			t.Errorf("LoadConfig = %+v, %v; want file-token, the form the header carries", cfg, err)
		}
	})
	t.Run("past the config's own limit", func(t *testing.T) {
		long := filepath.Join(t.TempDir(), "long")
		if err := os.WriteFile(long, []byte(strings.Repeat("t", 70000)), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := writeConfig(t, `{"server": "https://g.example"}`, 0o600)
		cfg, err := LoadConfig(dir, env(EnvTokenFile, long), hostname)
		if err != nil || len(cfg.Token) != 70000 {
			t.Errorf("LoadConfig: %v; want the whole 70000-byte token", err)
		}
	})
}

// A token file is blank by go/envx v3.0.0-dev.20's rule: White_Space and
// Default_Ignorable_Code_Point characters only. A Hangul filler and a
// grapheme joiner are blank; a NUL and U+0600, a format character Unicode
// leaves out of Default_Ignorable_Code_Point, are not.
func TestTokenFileBlankRule(t *testing.T) {
	tmp := t.TempDir()
	for _, tc := range []struct {
		name, content string
		blank         bool
	}{
		{"empty", "", true},
		{"a byte-order mark and a tab", "\ufeff\t\n", true},
		{"a Hangul filler", "\u3164", true},
		{"a combining grapheme joiner", "\u034f", true},
		{"a variation selector", "\ufe0f", true},
		{"an interlinear annotation anchor", "\ufff9", false},
		{"an Arabic number sign", "\u0600", false},
		{"a NUL", "\x00", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(tmp, strings.ReplaceAll(tc.name, " ", "-"))
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := tokenFromFile(func(name string) (string, bool) { return path, name == EnvTokenFile })
			const want = "secret file is blank (empty or only white space and default-ignorable characters)"
			switch {
			case tc.blank && (err == nil || !strings.Contains(err.Error(), want)):
				t.Errorf("answered %q, %v; want the blank refusal %q", got, err, want)
			case !tc.blank && (err != nil || got != tc.content):
				t.Errorf("answered %q, %v; want the file's content", got, err)
			}
		})
	}
}

// A GRELOT_TOKEN_FILE that is set but unusable is refused, whatever the
// config's token: the error names the variable and why, never its value. It
// offers unsetting the variable only when the config holds a token that
// would load in its place.
func TestLoadConfig_tokenFileRefusals(t *testing.T) {
	const sentinel = "sentinel-bearer-7f3a"
	tmp := t.TempDir()
	blank := filepath.Join(tmp, "blank")
	if err := os.WriteFile(blank, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	twoEndings := filepath.Join(tmp, "two-endings")
	if err := os.WriteFile(twoEndings, []byte(sentinel+"\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	interior := filepath.Join(tmp, "interior")
	if err := os.WriteFile(interior, []byte(sentinel+"\nX-Injected: 1"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretDir := filepath.Join(tmp, sentinel)
	if err := os.Mkdir(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// envx refuses every case but the last two, which load refuses itself.
	cases := []struct {
		name, value, want string
		envx              bool
	}{
		{"blank", "", "secret file path is blank", true},
		{"whitespace", "  ", "secret file path is blank", true},
		{"the token itself", sentinel, "secret file could not be read: open", true},
		{"a missing file", filepath.Join(tmp, sentinel+"-absent"), "secret file could not be read: open", true},
		{"a blank file", blank, "secret file is blank", true},
		{"a directory", secretDir, "not a regular file", true},
		{"a path Clean would rewrite", tmp + "/./" + sentinel, "path rejected", true},
		{"a second line ending", twoEndings, "names a file holding a character a header value cannot carry", false},
		{"an interior line feed", interior, "names a file holding a character a header value cannot carry", false},
	}
	const fallback = "or unset " + EnvTokenFile + " to use the config file's token"
	// Only a config token that loads on its own is a way out; a blank one, or
	// one a header cannot carry, would fail the next load.
	ownTokens := []struct {
		name, line string
		loads      bool
	}{
		{"none", "", false},
		{"usable", `, "token": "config-token"`, true},
		{"blank", `, "token": "  "`, false},
		{"two lines", `, "token": "config-token\nX-Injected: 1"`, false},
	}
	for _, c := range cases {
		for _, yt := range ownTokens {
			t.Run(fmt.Sprintf("%s/config token %s", c.name, yt.name), func(t *testing.T) {
				dir := writeConfig(t, `{"server": "https://g.example"`+yt.line+`}`, 0o600)
				_, err := LoadConfig(dir, env(EnvTokenFile, c.value), hostname)
				if err == nil {
					t.Fatal("LoadConfig succeeded, want a refusal")
				}
				msg := err.Error()
				if !strings.Contains(msg, EnvTokenFile) || !strings.Contains(msg, c.want) || strings.Contains(msg, sentinel) || strings.Contains(msg, tmp) {
					t.Errorf("err = %q, want %s and %q named and no path or token", msg, EnvTokenFile, c.want)
				}
				// GRELOT_TOKEN is no channel of the client, so no message offers it.
				if strings.Contains(strings.ReplaceAll(msg, EnvTokenFile, ""), string(tokenKey)) {
					t.Errorf("err = %q, which names %s, not a client channel", msg, tokenKey)
				}
				if got, want := strings.Contains(msg, fallback), c.envx && yt.loads; got != want {
					t.Errorf("err = %q offers the config token: %t, want %t", msg, got, want)
				}
			})
		}
	}
}

// GRELOT_TOKEN is the server's variable: a client that inherits it, beside
// a config token, still sends the config token.
func TestLoadConfig_ignoresTheServerTokenVariable(t *testing.T) {
	dir := writeConfig(t, `{"server": "https://g.example", "token": "config-token"}`, 0o600)
	cfg, err := LoadConfig(dir, env(string(tokenKey), "server-token"), hostname)
	if err != nil || cfg.Token != "config-token" {
		t.Errorf("LoadConfig = %+v, %v; want the config token, with %s ignored", cfg, err, tokenKey)
	}
}

func TestLoadConfig_missingFileNamesItAndTheKeys(t *testing.T) {
	dir := t.TempDir()
	_, err := LoadConfig(dir, env(), hostname)
	if err == nil {
		t.Fatal("LoadConfig with no file succeeded")
	}
	for _, want := range []string{ConfigFile(dir), `"server"`, `"token"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want it to name %q", err, want)
		}
	}
}

func TestLoadConfig_refusals(t *testing.T) {
	cases := []struct {
		name, content, want string
	}{
		{"no server", `{"token": "test-token"}`, "server is missing"},
		{"another scheme", `{"server": "ftp://g.example", "token": "t"}`, "not an http or https URL"},
		{"no host", `{"server": "https://", "token": "t"}`, "not an http or https URL"},
		{"a user", `{"server": "https://me:sentinel-pw-91c@g.example", "token": "t"}`, "not an http or https URL"},
		{"a query", `{"server": "https://g.example/?x=sentinel-pw-91c", "token": "t"}`, "not an http or https URL"},
		{"a fragment", `{"server": "https://g.example/#x", "token": "t"}`, "not an http or https URL"},
		{"an empty query", `{"server": "https://g.example/?", "token": "t"}`, "not an http or https URL"},
		{"an empty fragment", `{"server": "https://g.example/#", "token": "t"}`, "not an http or https URL"},
		{"a host that is not ASCII", `{"server": "https://bücher.example", "token": "t"}`, "not ASCII"},
		{"no token", `{"server": "https://g.example"}`, "token is missing"},
		{"a blank token", `{"server": "https://g.example", "token": "  "}`, "token is missing"},
		{"a token a header cannot carry", `{"server": "https://g.example", "token": "sentinel-pw-91c\nX-Injected: 1"}`, "token holds a character a header value cannot carry"},
		{"a token with a DEL byte", `{"server": "https://g.example", "token": "sentinel-pw-91c\u007f"}`, "token holds a character a header value cannot carry"},
		{"an unknown key", `{"server": "https://g.example", "token": "t", "root": "/workspace"}`, "root"},
		{"YAML", "server: https://g.example\ntoken: sentinel-pw-91c\n", "line 1 is not JSON"},
		{"a machine on two lines", `{"server": "https://g.example", "token": "t", "machine": "a\nb"}`, "machine is a name"},
		{"an environment reference", `{"server": "https://g.example", "token": "${GRELOT_SECRET}"}`, "${GRELOT_SECRET}"},
		{"a repo remote with no host", `{"server": "https://g.example", "token": "t", "repos": {"/srv/git/docs": "docs"}}`, `remote named "docs"`},
		{"a repo remote with a user and no host", `{"server": "https://g.example", "token": "t", "repos": {"https://me:sentinel-pw-91c@/o/docs": "docs"}}`, `remote named "docs"`},
		{"a repo name refused under a remote with a user", `{"server": "https://g.example", "token": "t", "repos": {"https://me:sentinel-pw-91c@github.com/o/docs": ".."}}`, `remote named ".."`},
		{"a repo name refused under a scheme-less remote with a user", `{"server": "https://g.example", "token": "t", "repos": {"me:sentinel-pw-91c@github.com/o/docs": ".."}}`, `remote named ".."`},
		{"an empty repo name", `{"server": "https://g.example", "token": "t", "repos": {"github.com/o/docs": ""}}`, "one path component"},
		{"a dot-dot repo name", `{"server": "https://g.example", "token": "t", "repos": {"github.com/o/docs": ".."}}`, "one path component"},
		{"a dot repo name", `{"server": "https://g.example", "token": "t", "repos": {"github.com/o/docs": "."}}`, "one path component"},
		{"a repo name with a slash", `{"server": "https://g.example", "token": "t", "repos": {"github.com/o/docs": "team/docs"}}`, "one path component"},
		{"a repo name with a backslash", `{"server": "https://g.example", "token": "t", "repos": {"github.com/o/docs": "team\\docs"}}`, "one path component"},
		{"two spellings with two names", `{"server": "https://g.example", "token": "t", "repos": {"github.com/o/docs": "a", "git@github.com:o/docs.git": "b"}}`, "two spellings"},
		{"two spellings of a scheme-less remote with a user", `{"server": "https://g.example", "token": "t", "repos": {"me:sentinel-pw-91c@github.com/o/docs": "a", "me:sentinel-pw-91c@github.com/o/docs.git": "b"}}`, "two spellings"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := writeConfig(t, c.content, 0o600)
			_, err := LoadConfig(dir, env(), hostname)
			if err == nil {
				t.Fatal("LoadConfig succeeded, want a refusal")
			}
			if !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), ConfigFile(dir)) {
				t.Errorf("err = %q, want it to name %q and the file", err, c.want)
			}
			if strings.Contains(err.Error(), "sentinel-pw-91c") {
				t.Errorf("err carries the URL's credential: %d bytes", len(err.Error()))
			}
		})
	}
}

func TestLoadConfig_twoSpellingsWithOneNameAccepted(t *testing.T) {
	dir := writeConfig(t, `{"server": "https://g.example", "token": "t", "repos": {"github.com/o/docs": "d", "git@github.com:o/docs.git": "d"}}`, 0o600)
	cfg, err := LoadConfig(dir, env(), hostname)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !maps.Equal(cfg.Repos, map[string]string{"github.com/o/docs": "d"}) {
		t.Errorf("Repos = %v, want one entry", cfg.Repos)
	}
}

func TestLoadConfig_noMachine(t *testing.T) {
	dir := writeConfig(t, `{"server": "https://g.example", "token": "t"}`, 0o600)
	_, err := LoadConfig(dir, env(), func() (string, error) { return "", os.ErrNotExist })
	if err == nil || !strings.Contains(err.Error(), `add "machine": "<name>"`) {
		t.Errorf("err = %v, want the line to add", err)
	}
}

// "A file of version 1 is refused with one sentence that says what to write."
func TestLoadConfig_ofVersion1(t *testing.T) {
	dir := t.TempDir()
	old := strings.TrimSuffix(ConfigFile(dir), "json") + "yaml"
	if err := os.MkdirAll(filepath.Dir(old), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("server: https://g.example\ntoken: sentinel-pw-91c\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadConfig(dir, env(), hostname)
	if err == nil || !strings.Contains(err.Error(), "config.yaml is of version 1: write "+form) || strings.Contains(err.Error(), "sentinel") {
		t.Errorf("err = %v, want what to write into %s", err, ConfigFile(dir))
	}
}

// "`update --check` works without a key."
func TestLoadSettings(t *testing.T) {
	dir := writeConfig(t, `{"server": "https://g.example/", "provider": " alpha "}`, 0o600)
	if c, err := LoadSettings(dir); err != nil || c.Server != "https://g.example" || c.Provider != "alpha" {
		t.Errorf("LoadSettings() = %+v, %v", c, err)
	}
	if _, err := LoadSettings(writeConfig(t, `{"server": "https://g.example/?q"}`, 0o600)); err == nil || !strings.Contains(err.Error(), "client config ") {
		t.Errorf("LoadSettings() = %v, want that the address is refused", err)
	}
}
