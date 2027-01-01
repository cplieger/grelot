//go:build linux

package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/people/peopletest"
	"github.com/cplieger/grelot/internal/transport"
	"github.com/cplieger/grelot/internal/wire"
)

const keyOfMarotte = "sentinel-key-of-marotte"

// marotte stands in for the tool: it notes what it is sent, and answers with its status.
type marotte struct {
	*httptest.Server
	got    chan noted
	answer atomic.Pointer[http.HandlerFunc]
}

type noted struct {
	at                  time.Time
	path, key, text, id string
}

func newMarotte(t *testing.T) *marotte {
	t.Helper()
	m := &marotte{got: make(chan noted, 1000)}
	m.says(http.StatusAccepted, "")
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Text string `json:"text"`
			Key  string `json:"dedupe_key"`
		}
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			t.Error(err)
		}
		_, _ = io.Copy(io.Discard, r.Body) // or the server does not hear that the caller has gone
		m.got <- noted{path: r.URL.Path, key: r.Header.Get("Authorization"), text: b.Text, id: b.Key}
		(*m.answer.Load())(w, r)
	}))
	t.Cleanup(m.Close)
	return m
}

// says has it answer with a status, and with how long to wait.
func (m *marotte) says(status int, wait string) {
	m.answer.Store(new(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if wait != "" {
			w.Header().Set("Retry-After", wait)
		}
		w.WriteHeader(status)
	})))
}

// saving is what a person types to connect it for the agents of machine one.
func (l *lab) saving(address, key string) map[string]any {
	return map[string]any{"name": "chats", "template": "marotte", "tool": "claude", "key": l.numberOf("one"), "active": true, "values": map[string]string{"address": address, "key": key}}
}

func TestConnections(t *testing.T) {
	l := newLab(t)
	defer l.end()
	m := newMarotte(t)
	l.reach.Servers = []string{m.URL} // a test has it on this machine
	made := say[Connection](l, userName, "POST", "/api/connections/add", l.saving(m.URL, keyOfMarotte))
	if made.ID != 1 || made.Name != "chats" || made.Machine != "one" || int64(made.Key) != l.numberOf("one") || !slices.Equal(made.Secrets, []string{"address", "key"}) || len(made.Values) != 0 || !strings.HasSuffix(m.URL, made.Server) || !made.Active || made.Again {
		t.Errorf("%+v", made)
	}
	put := func(tag string, b map[string]any, cookie *http.Cookie) (int, string) {
		r := l.request(userName, "PUT", "/api/connections/1", b)
		r.Header.Set("If-Match", `"`+tag+`"`)
		if cookie != nil {
			r.Header.Del("Cookie")
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		l.Handler().ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	accounts, err := l.on.files.DB(people.FileName)
	if err != nil {
		t.Fatal(err)
	}
	long := peopletest.SignedIn(t, accounts, "long ago", time.Now().Add(-72*time.Hour))
	other := newMarotte(t)
	l.reach.Servers = append(l.reach.Servers, other.URL)
	for name, c := range map[string]struct {
		change func(map[string]any)
		tag    string
		cookie *http.Cookie
		status int
		says   string
	}{
		"another state":                     {nil, "7", nil, 412, "stale_version"},
		"no such tool":                      {func(b map[string]any) { b["template"] = "nothing" }, made.Tag, nil, 400, `"path":"template"`},
		"no such key":                       {func(b map[string]any) { b["key"] = 99 }, made.Tag, nil, 400, `"path":"key"`},
		"a name with a space":               {func(b map[string]any) { b["name"] = "my chats" }, made.Tag, nil, 400, `"path":"name"`},
		"a tool with a space":               {func(b map[string]any) { b["tool"] = "my tool" }, made.Tag, nil, 400, `"path":"tool"`},
		"no address":                        {func(b map[string]any) { b["values"] = map[string]string{"address": "marotte"} }, made.Tag, nil, 400, `"path":"values.address"`},
		"one of the link alone":             {func(b map[string]any) { b["values"] = map[string]string{"address": "http://[fe80::a9fe:a9fe]"} }, made.Tag, nil, 400, "not_allowed"},
		"its own machine":                   {func(b map[string]any) { b["values"] = map[string]string{"address": "http://127.0.0.1:9"} }, made.Tag, nil, 400, "not_allowed"},
		"a public one in clear":             {func(b map[string]any) { b["values"] = map[string]string{"address": "http://203.0.113.7"} }, made.Tag, nil, 400, "not_allowed"},
		"a session":                         {func(b map[string]any) { b["values"] = map[string]string{"session": "1"} }, made.Tag, nil, 400, `"path":"values"`},
		"its key elsewhere, long signed in": {func(b map[string]any) { b["values"] = map[string]string{"address": other.URL} }, made.Tag, long, 403, "auth_recent_auth_required"},
	} {
		b := l.saving("", "")
		if c.change != nil {
			c.change(b)
		}
		if status, body := put(c.tag, b, c.cookie); status != c.status || !strings.Contains(body, c.says) {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
	b := l.saving("", "")
	b["name"] = "my-chats"
	if status, body := put(made.Tag, b, long); status != http.StatusOK || !strings.Contains(body, "my-chats") {
		t.Errorf("another name: %d %s", status, body)
	}
	all := say[Connections](l, userName, "GET", "/api/connections", nil).Connections
	if len(all) != 1 || all[0].Name != "my-chats" || all[0].Tag == made.Tag || !slices.Equal(all[0].Secrets, made.Secrets) {
		t.Errorf("%+v", all)
	}
	if text := l.log.String(); strings.Contains(text, keyOfMarotte) {
		t.Errorf("the log has the key:\n%s", text)
	}
	w := httptest.NewRecorder()
	if l.Handler().ServeHTTP(w, l.request("ann", "GET", "/api/connections", nil)); w.Code != http.StatusForbidden {
		t.Errorf("an agent is answered %d %s", w.Code, w.Body)
	}
	say[wire.Said](l, userName, "DELETE", "/api/connections/1", nil)
	if all := say[Connections](l, userName, "GET", "/api/connections", nil).Connections; len(all) != 0 {
		t.Errorf("%+v is left", all)
	}
}

func TestConnections_templates(t *testing.T) {
	l := newLab(t)
	defer l.end()
	all := say[Connections](l, userName, "GET", "/api/connections", nil).Templates
	if len(all) != 1 || all[0].ID != "marotte" || all[0].Own || len(all[0].Fields) != 2 || all[0].Fields[0].Kind != "address" || all[0].Fields[1].Kind != "secret" {
		t.Errorf("%+v", all)
	}
	put := func(name, text string) {
		if err := os.WriteFile(filepath.Join(l.templates.dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(l.templates.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	put("chat.json", `{"version":1,"name":"My chat","request":{"address":"https://chat.example/say","body":"{{text}}"}}`)
	put("marotte.json", `{"version":1,`)
	if all := say[Connections](l, userName, "GET", "/api/connections", nil).Templates; len(all) != 1 || all[0].ID != "chat" || !all[0].Own || len(all[0].Fields) != 0 {
		t.Errorf("with a folder: %+v", all)
	}
	is, err := l.Conditions(t.Context())
	if err != nil || len(is) != 1 || is[0].Code != condTemplate || is[0].ID != "marotte" {
		t.Errorf("%+v %v", is, err)
	}
	if got := l.figure(`grelot_condition{code="connection_file_invalid",id="marotte"}`); got != "1" {
		t.Errorf("the page of numbers says %q", got)
	}
}

func TestConnections_test(t *testing.T) {
	l := newLab(t)
	defer l.end()
	m := newMarotte(t)
	l.reach.Servers = []string{m.URL} // a test has it on this machine
	l.register("ann", "eve")
	test := l.saving(m.URL, keyOfMarotte)
	delete(test, "name")
	delete(test, "active")
	test["agent"] = "ann"
	if got := say[Tested](l, userName, "POST", "/api/connections/test", test); got.Outcome != "accepted" || got.Status != http.StatusAccepted || got.Reason != "" {
		t.Errorf("%+v", got)
	}
	if got := <-m.got; got.path != "/api/sessions/"+l.session("ann").ID+"/notify" || got.key != "Bearer "+keyOfMarotte || got.text != transport.TestLine || got.id == "" {
		t.Errorf("%+v", got)
	}
	m.says(http.StatusUnauthorized, "")
	say[Connection](l, userName, "POST", "/api/connections/add", l.saving(m.URL, keyOfMarotte))
	test["connection"], test["values"] = 1, map[string]string{}
	if got := say[Tested](l, userName, "POST", "/api/connections/test", test); got.Outcome != "never" || got.Status != http.StatusUnauthorized || got.Reason == "" {
		t.Errorf("%+v", got)
	}
	<-m.got
	test["agent"] = "joe"
	w := httptest.NewRecorder()
	l.Handler().ServeHTTP(w, l.request(userName, "POST", "/api/connections/test", test))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"path":"agent"`) {
		t.Errorf("nobody there: %d %s", w.Code, w.Body)
	}
	if text := l.log.String(); strings.Contains(text, keyOfMarotte) || strings.Contains(text, "/sessions/") || strings.Count(text, "connections.connection.tested") != 2 {
		t.Errorf("the log says:\n%s", text)
	}
}
