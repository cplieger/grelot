//go:build linux

package server

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/grelot/internal/store"
)

// clearConfigEnv unsets every key LoadConfig reads. Unset, not blank: a
// blank GRELOT_TOKEN_FILE is a refusal of its own.
func clearConfigEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"GRELOT_TOKEN", "GRELOT_TOKEN_FILE", "GRELOT_PATH_ROOT", "STORE_PATH",
		"STORE_MAX_BYTES", "THREAD_TTL", "DORMANT_TTL", "RESERVATION_MAX_TTL", "PROVIDERS_DIR",
		"http_proxy", "HTTP_PROXY", "https_proxy", "HTTPS_PROXY", "no_proxy", "NO_PROXY",
	} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLoadConfig_defaults(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("GRELOT_TOKEN", "test-token")
	c, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		PathRoot: "/workspace", StorePath: "/data/grelot.db",
		MaxBytes: 512 << 20, ThreadTTL: 72 * time.Hour, DormantTTL: 72 * time.Hour, ReservationMaxTTL: 8 * time.Hour,
		ProvidersDir: "/providers",
	}
	if got := c.Token.Reveal(); got != "test-token" {
		t.Errorf("token %q, want test-token", got)
	}
	if printed := fmt.Sprintf("%+v %#v", c, c); strings.Contains(printed, "test-token") {
		t.Errorf("a printed config shows the token: %s", printed)
	}
	if got := proxyFor(t, c, "https://door.example/notify"); got != "" {
		t.Errorf("proxy %q with nothing set, want a direct dial", got)
	}
	if c.Token, c.Proxy = (masked.Secret{}), nil; !reflect.DeepEqual(c, want) {
		t.Errorf("config %+v, want %+v", c, want)
	}
	if want.MaxBytes != store.DefaultMaxBytes {
		t.Errorf("the default ceiling is not the store's")
	}
}

func TestLoadConfig_aBlankTokenFileNamesTheKey(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("GRELOT_TOKEN", "a-good-token")
	t.Setenv("GRELOT_TOKEN_FILE", "")
	_, err := LoadConfig()
	if err == nil || !strings.Contains(err.Error(), "GRELOT_TOKEN_FILE is set but blank") || strings.Contains(err.Error(), "a-good-token") {
		t.Errorf("LoadConfig with a blank GRELOT_TOKEN_FILE: %v, want the key named as blank and no token", err)
	}
}

// TestLoadConfig_aFailedTokenFileSaysWhy proves a selected GRELOT_TOKEN_FILE
// that cannot answer is refused with envx's reason, naming the file variable,
// and never with advice to fix GRELOT_TOKEN, which the file overrides.
func TestLoadConfig_aFailedTokenFileSaysWhy(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, content []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	const token = "a-good-token-sentinel"
	for _, tc := range []struct {
		name, path, reason string
	}{
		{"a directory", dir, "not a regular file"},
		{"a missing mount", filepath.Join(dir, "absent"), "could not be read"},
		{"an oversized file", write("big", make([]byte, 1<<20+1)), "1048576 byte limit"},
		{"a blank file", write("blank", []byte(" \n")), "blank"},
		{"a non-canonical path", dir + "//token", "must be clean"},
		{"the token itself as the path", token, "could not be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv("GRELOT_TOKEN", token)
			t.Setenv("GRELOT_TOKEN_FILE", tc.path)
			_, err := LoadConfig()
			if err == nil {
				t.Fatal("LoadConfig accepted a failed GRELOT_TOKEN_FILE")
			}
			msg := err.Error()
			if !strings.Contains(msg, "GRELOT_TOKEN_FILE") || !strings.Contains(msg, tc.reason) {
				t.Errorf("err %q, want GRELOT_TOKEN_FILE and %q named", msg, tc.reason)
			}
			if strings.Contains(msg, "must hold the bearer token") {
				t.Errorf("err %q gives the missing-token advice for a failed file", msg)
			}
			if strings.Contains(msg, token) || strings.Contains(msg, dir) {
				t.Errorf("err %q carries the token or the path", msg)
			}
		})
	}
}

// TestLoadConfig_aTokenNoClientCanSendIsRefused proves a token a client's
// header cannot carry as written is refused naming its channel, never the
// token, rather than starting a server that answers every client 401.
func TestLoadConfig_aTokenNoClientCanSendIsRefused(t *testing.T) {
	const token = "a-good-token-sentinel"
	for _, tc := range []struct {
		name, env, file, channel string
	}{
		{"a padded file", "", token + " \n", "GRELOT_TOKEN_FILE names a file"},
		{"a file with a second line ending", "", token + "\n\n", "GRELOT_TOKEN_FILE names a file"},
		{"a file with a control byte", "", "a-good\x01token-sentinel\n", "GRELOT_TOKEN_FILE names a file"},
		{"a padded variable", "\t" + token, "", "GRELOT_TOKEN holds"},
		{"a variable with a line ending", token + "\n", "", "GRELOT_TOKEN holds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			if tc.file != "" {
				p := filepath.Join(t.TempDir(), "token")
				if err := os.WriteFile(p, []byte(tc.file), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("GRELOT_TOKEN_FILE", p)
			} else {
				t.Setenv("GRELOT_TOKEN", tc.env)
			}
			_, err := LoadConfig()
			if err == nil || !strings.Contains(err.Error(), tc.channel) || !strings.Contains(err.Error(), "cannot send") {
				t.Fatalf("err %v, want %q and the reason named", err, tc.channel)
			}
			if strings.Contains(err.Error(), token) {
				t.Errorf("err %q carries the token", err)
			}
		})
	}
}

// TestLoadConfig_aMissingTokenNamesBothChannels proves the refusal for no
// token at all says where the token or its file's name goes.
func TestLoadConfig_theExampleTokenIsRefused(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("GRELOT_TOKEN", "change-me-to-a-long-random-string")
	if _, err := LoadConfig(); err == nil || !strings.Contains(err.Error(), "the one from the example") {
		t.Errorf("LoadConfig with the token the example shipped: %v, want it refused as readable by everybody", err)
	}
}

func TestLoadConfig_aMissingTokenNamesBothChannels(t *testing.T) {
	clearConfigEnv(t)
	_, err := LoadConfig()
	want := "GRELOT_TOKEN is not set: put the bearer token every client sends in GRELOT_TOKEN, or the name of a file holding it in GRELOT_TOKEN_FILE"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("err %v, want %q", err, want)
	}
}

func TestLoadConfig_aBlankTokenIsNotAMissingOne(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("GRELOT_TOKEN", "")
	_, err := LoadConfig()
	if err == nil || !strings.Contains(err.Error(), "secret GRELOT_TOKEN: secret is blank") || strings.Contains(err.Error(), "is not set") {
		t.Errorf("err %v, want envx's blank-secret refusal naming GRELOT_TOKEN", err)
	}
}

func TestLoadConfig_theTokenFileDecidesBesideABlankToken(t *testing.T) {
	clearConfigEnv(t)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GRELOT_TOKEN", "")
	t.Setenv("GRELOT_TOKEN_FILE", tokenFile)
	c, err := LoadConfig()
	if err != nil || c.Token.Reveal() != "file-token" {
		t.Errorf("LoadConfig = %v; want the file's token", err)
	}
}

func TestLoadConfig_readsEachKey(t *testing.T) {
	clearConfigEnv(t)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GRELOT_TOKEN_FILE", tokenFile)
	t.Setenv("GRELOT_PATH_ROOT", "/src")
	t.Setenv("STORE_PATH", "/var/lib/grelot/g.db")
	t.Setenv("STORE_MAX_BYTES", "1048576")
	t.Setenv("THREAD_TTL", "24h")
	t.Setenv("DORMANT_TTL", "12h")
	t.Setenv("RESERVATION_MAX_TTL", "2h")
	t.Setenv("PROVIDERS_DIR", "/etc/grelot/providers")
	t.Setenv("HTTPS_PROXY", "http://proxy.example:3128")
	c, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		PathRoot: "/src", StorePath: "/var/lib/grelot/g.db",
		MaxBytes: 1 << 20, ThreadTTL: 24 * time.Hour, DormantTTL: 12 * time.Hour, ReservationMaxTTL: 2 * time.Hour,
		ProvidersDir: "/etc/grelot/providers",
	}
	if got := c.Token.Reveal(); got != "file-token" {
		t.Errorf("token %q, want file-token trimmed", got)
	}
	if got := proxyFor(t, c, "https://door.example/notify"); got != "http://proxy.example:3128" {
		t.Errorf("proxy %q, want HTTPS_PROXY's", got)
	}
	if c.Token, c.Proxy = (masked.Secret{}), nil; !reflect.DeepEqual(c, want) {
		t.Errorf("config %+v, want %+v", c, want)
	}
}

// proxyFor is the proxy c sends a request for target through, "" for a
// direct dial, which a nil Proxy also means.
func proxyFor(t *testing.T, c Config, target string) string {
	t.Helper()
	if c.Proxy == nil {
		return ""
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	u, err := c.Proxy(req)
	if err != nil {
		t.Fatalf("proxy for %s: %v", target, err)
	}
	if u == nil {
		return ""
	}
	return u.String()
}

func TestLoadConfig_takesASOCKSProxy(t *testing.T) {
	for _, proxy := range []string{"socks5://proxy.example:1080", "socks5h://proxy.example:1080"} {
		t.Run(proxy, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv("GRELOT_TOKEN", "a-good-token")
			t.Setenv("HTTPS_PROXY", proxy)
			c, err := LoadConfig()
			if err != nil {
				t.Fatal(err)
			}
			if got := proxyFor(t, c, "https://door.example/notify"); got != proxy {
				t.Errorf("proxy %q, want %q", got, proxy)
			}
		})
	}
}

func TestLoadConfig_aMalformedProxyNamesTheKey(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("GRELOT_TOKEN", "a-good-token")
	const password = "proxy-pass-91c"
	t.Setenv("https_proxy", "http://user:"+password+"@proxy.example:99999")
	_, err := LoadConfig()
	if err == nil || err.Error() != "environment variable https_proxy: not a valid proxy setting" {
		t.Fatalf("err %v, want https_proxy named as not a valid proxy setting", err)
	}
	if msg := err.Error(); strings.Contains(msg, password) || strings.Contains(msg, "proxy.example") {
		t.Errorf("err %q carries the value", msg)
	}
}

func TestLoadConfig_refusalsNameTheKey(t *testing.T) {
	for _, tc := range []struct {
		key, value string
	}{
		{"GRELOT_TOKEN", ""},
		{"GRELOT_PATH_ROOT", "workspace"},
		{"GRELOT_PATH_ROOT", "/workspace/"},
		{"GRELOT_PATH_ROOT", "/workspace/../src"},
		{"STORE_PATH", "/data/"},
		{"STORE_PATH", "/data/."},
		{"STORE_PATH", "/data/.."},
		{"STORE_PATH", ".."},
		{"STORE_MAX_BYTES", "lots"},
		{"STORE_MAX_BYTES", "0"},
		{"THREAD_TTL", "72"},
		{"DORMANT_TTL", "-1h"},
		{"RESERVATION_MAX_TTL", "soon"},
		{"PROVIDERS_DIR", "providers"},
		{"PROVIDERS_DIR", "/providers/"},
		{"PROVIDERS_DIR", "/srv/../providers"},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv("GRELOT_TOKEN", "a-secret-value")
			t.Setenv(tc.key, tc.value)
			_, err := LoadConfig()
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("err %v, want one naming %s", err, tc.key)
			}
			if strings.Contains(err.Error(), "a-secret-value") {
				t.Errorf("err %q carries the token", err)
			}
		})
	}
}

// A fresh file is bbolt's first 16 MiB growth step, nearly all unwritten,
// so the ceiling must count only the pages written.
func TestStoreMaxBytes_aSmallCeilingTakesPostsOnAFreshStore(t *testing.T) {
	h := newHarnessWith(t, store.Options{MaxBytes: 16 << 20})
	h.mustRegister(sessA, "writer")
	h.mustRegister(sessB, "reader")
	r := h.as(sessA, http.MethodPost, "/v1/posts", postBody(map[string]any{"agent": "reader"}, "first", "a body"))
	if r.status != http.StatusCreated {
		t.Errorf("first post on a fresh store under a 16 MiB ceiling: %d %s, want 201", r.status, r.raw)
	}
}

func TestListenAddr(t *testing.T) {
	for _, tc := range []struct{ name, env, want string }{
		{"unset gives the image's port", "", ":9737"},
		{"a value is kept", "127.0.0.1:9999", "127.0.0.1:9999"},
		{"edge spaces are cut", "  0.0.0.0:9999 \t", "0.0.0.0:9999"},
		{"invisible padding is cut", "\u200b:9999\u00ad", ":9999"},
		{"only blanks gives the image's port", " \ufeff ", ":9737"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LISTEN_ADDR", tc.env)
			if got := ListenAddr(); got != tc.want {
				t.Errorf("ListenAddr() = %q, want %q", got, tc.want)
			}
		})
	}
}
