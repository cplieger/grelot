//go:build linux

package server

import (
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cplieger/grelot/internal/store"
)

const doorSecret = "door-secret-value-42"

// setSecret sets key to value, unset for "", and unsets key_FILE, which
// envx reads in key's place: an inherited one would swap in its credential.
func setSecret(t *testing.T, key, value string) {
	t.Helper()
	t.Setenv(key+"_FILE", "")
	if err := os.Unsetenv(key + "_FILE"); err != nil {
		t.Fatal(err)
	}
	t.Setenv(key, value)
	if value == "" {
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
}

// doorFile is a provider file named name with one http door whose
// Authorization header reads the secret secretName; match, when set, is
// the door's match line.
func doorFile(name, secretName, match string) string {
	return doorFileAt("https://receiver.test", name, secretName, match)
}

// doorFileAt is doorFile with its door posting to base.
func doorFileAt(base, name, secretName, match string) string {
	return "name: " + name + "\ndoors:\n  - name: push\n    layer: 1\n    transport: http\n" +
		"    url: '" + base + "/notify/{{path .Session}}'\n" +
		"    body: '{\"line\": {{json .Line}}, \"key\": {{json .DedupeKey}}, \"name\": {{json .Identity}}}'\n" +
		"    headers: {Authorization: 'Bearer {{secret \"" + secretName + "\"}}'}\n" +
		"    dedupe_window: 10m\n    gone: [404, 410]\n" + match
}

// providers is a folder of the given name, content pairs, each name a
// file stem.
func providers(pairs ...string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for i := 0; i+1 < len(pairs); i += 2 {
		fsys[pairs[i]+".yaml"] = &fstest.MapFile{Data: []byte(pairs[i+1])}
	}
	return fsys
}

// withProviders serves the harness from fsys as its providers folder.
func withProviders(fsys fs.FS) func(*Options) {
	return func(o *Options) { o.Providers = fsys }
}

// attrs flattens one record's attributes.
func attrs(r slog.Record) map[string]string {
	out := map[string]string{}
	r.Attrs(func(a slog.Attr) bool {
		out[a.Key] = a.Value.String()
		return true
	})
	return out
}

func (h *harness) invalidLines() []map[string]string {
	var out []map[string]string
	for _, r := range h.logs.lines(slog.LevelError, msgProviderInvalid) {
		out = append(out, attrs(r))
	}
	return out
}

func TestDoors_aFileThatFailsToLoadIsSkippedWithOneLine(t *testing.T) {
	setSecret(t, doorTokenEnv, doorSecret)
	h := newHarnessWith(t, store.Options{}, withProviders(providers(
		"broken", "name: broken\nno_such_key: 1\n",
		"testhost", doorFile("testhost", "door_token", ""),
	)))
	lines := h.invalidLines()
	if len(lines) != 1 {
		t.Fatalf("provider invalid lines = %v, want one", lines)
	}
	if lines[0]["provider"] != "broken" || lines[0]["problem"] == "" {
		t.Errorf("line = %v, want the broken file named with its problem", lines[0])
	}
	if got := h.srv.redact("x " + doorSecret); strings.Contains(got, doorSecret) {
		t.Errorf("redact = %q, want the loaded file's secret cut", got)
	}
}

func TestDoors_twoDoorsThatCanMatchOneIdentitySkipTheLaterFile(t *testing.T) {
	setSecret(t, doorTokenEnv, doorSecret)
	h := newHarnessWith(t, store.Options{}, withProviders(providers(
		"alpha", doorFile("alpha", "door_token", "    match: {provider: testhost}\n"),
		"testhost", doorFile("testhost", "door_token", "    match: {host: host-a/app}\n"),
	)))
	lines := h.invalidLines()
	if len(lines) != 1 {
		t.Fatalf("provider invalid lines = %v, want one", lines)
	}
	if lines[0]["provider"] != "testhost" || !strings.Contains(lines[0]["problem"], "alpha") {
		t.Errorf("line = %v, want testhost skipped naming alpha", lines[0])
	}
}

func TestDoors_aBadOrUnsetSecretMakesTheFileInvalid(t *testing.T) {
	for _, tc := range []struct {
		name, secretName, value, wantProblem string
	}{
		{"a name outside the secret alphabet", "Door-Token", doorSecret, "secret"},
		{"an unset secret", "door_token", "", "SECRET_DOOR_TOKEN is not set"},
		{"a value no header can carry", "door_token", doorSecret + "\r\nX-Injected: 1", "SECRET_DOOR_TOKEN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setSecret(t, doorTokenEnv, tc.value)
			h := newHarnessWith(t, store.Options{}, withProviders(providers(
				"testhost", doorFile("testhost", tc.secretName, ""),
			)))
			lines := h.invalidLines()
			if len(lines) != 1 {
				t.Fatalf("provider invalid lines = %v, want one", lines)
			}
			l := lines[0]
			if l["provider"] != "testhost" || l["key"] == "" || !strings.Contains(l["problem"], tc.wantProblem) {
				t.Errorf("line = %v, want testhost with the key named and %q in the problem", l, tc.wantProblem)
			}
			if strings.Contains(h.logs.text(), doorSecret) {
				t.Errorf("the log carries the secret's value:\n%s", h.logs.text())
			}
		})
	}
}

// unreadable is a folder every read of fails.
type unreadable struct{}

func (unreadable) Open(string) (fs.File, error) { return nil, fs.ErrPermission }

func TestDoors_anUnreadableFolderIsOneLineAndNoDoor(t *testing.T) {
	h := newHarnessWith(t, store.Options{}, withProviders(unreadable{}))
	lines := h.invalidLines()
	if len(lines) != 1 || lines[0]["key"] != "PROVIDERS_DIR" {
		t.Errorf("provider invalid lines = %v, want one naming PROVIDERS_DIR", lines)
	}
	for _, r := range h.logs.lines(slog.LevelError, msgProviderInvalid) {
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "key" && a.Value.Kind() != slog.KindString {
				t.Errorf("key attribute is a %v, want a string a JSON handler writes as the name", a.Value.Kind())
			}
			return true
		})
	}
}

func TestDoors_aMissingFolderHoldsNoDoorAndLogsNothing(t *testing.T) {
	h := newHarnessWith(t, store.Options{}, func(o *Options) { o.Config.ProvidersDir = filepath.Join(t.TempDir(), "absent") })
	if lines := h.invalidLines(); len(lines) != 0 {
		t.Errorf("provider invalid lines = %v, want none", lines)
	}
}

func TestPost_aDoorSecretIsCutFromTheLogLine(t *testing.T) {
	setSecret(t, doorTokenEnv, doorSecret)
	h := newHarnessWith(t, store.Options{}, withProviders(providers("testhost", doorFile("testhost", "door_token", ""))))
	h.mustRegister(sessA, "sender")
	h.mustRegister(sessB, "reader")
	r := h.as(sessA, http.MethodPost, "/v1/posts",
		postBody(map[string]any{"agent": "reader"}, "about "+doorSecret, "the key is "+doorSecret))
	if r.status != http.StatusCreated {
		t.Fatalf("post: %d %s", r.status, r.raw)
	}
	lines := h.logs.lines(slog.LevelInfo, "message posted")
	if len(lines) != 1 {
		t.Fatalf("message posted lines = %d, want 1", len(lines))
	}
	a := attrs(lines[0])
	for _, k := range []string{"subject", "body"} {
		if strings.Contains(a[k], doorSecret) || !strings.Contains(a[k], "[redacted]") {
			t.Errorf("%s = %q, want the door secret redacted", k, a[k])
		}
	}
}
