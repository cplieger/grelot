//go:build linux

package main_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/people/peopletest"
	"github.com/cplieger/grelot/internal/server"
	"github.com/cplieger/grelot/internal/wire"
)

// asPerson makes a call with the sign-in of the person, as a page does.
func (r *running) asPerson(method, path string, body any, more ...header) answer {
	r.t.Helper()
	if r.cookie == nil {
		r.cookie = peopletest.Cookie("now")
	}
	send := func(method, path string, body any, account string) answer {
		got, err := agent{r: r}.send(r.t.Context(), method, path, body, append(more, header{"Authorization", ""}, header{wire.HeaderSession, ""},
			header{"Cookie", r.cookie.String()}, header{"Sec-Fetch-Site", "same-origin"}, header{"Account-Expect", account})...)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, c := range (&http.Response{Header: got.header}).Cookies() {
			if c.Name == r.cookie.Name && c.Value != "" { // a call that makes a key gives another one
				r.cookie = &http.Cookie{Name: c.Name, Value: c.Value}
			}
		}
		return got
	}
	return send(method, path, body, send("GET", "/api/auth/me", nil, "").header.Get("Account-Hint"))
}

// output1 is what a command writes for a script, without what it says beside it.
func output1(t testing.TB, r *running, args ...string) string {
	t.Helper()
	c := prepared(r.dir, program, args...)
	var out, said bytes.Buffer
	c.Stdout, c.Stderr = &out, &said
	if err := c.Run(); err != nil {
		t.Fatalf("%v: %v %s", args, err, said.String())
	}
	return out.String()
}

// keyOf is the number of the key of a machine, as the list has it.
func (r *running) keyOf(machine string) int64 {
	r.t.Helper()
	return keyIn(r.t, r.asPerson("GET", "/api/auth/apikeys", nil).body, machine)
}

func (b *browser) keyOf(machine string) int64 {
	b.t.Helper()
	_, got := b.call(http.MethodGet, "/api/auth/apikeys", nil)
	return keyIn(b.t, got, machine)
}

func keyIn(t testing.TB, body []byte, machine string) int64 {
	t.Helper()
	var list []struct {
		ID    int64  `json:"id"`
		Label string `json:"label"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("%v in %s", err, body)
	}
	for _, k := range list {
		if k.Label == machine {
			return k.ID
		}
	}
	t.Fatalf("no key of %s in %s", machine, body)
	return 0
}

// "A key for each machine: made by the person and on the server, shown once, named after the machine", and "taking it back ends its
// waiting calls at once". Nothing else ever says what the key is.
func TestKeys(t *testing.T) {
	r := start(t, "")
	ann := r.register("ann")

	var key struct {
		Key string `json:"key"`
	}
	made := r.asPerson("POST", "/api/auth/apikeys", map[string]any{"label": "laptop", "rights": []string{"use"}})
	if err := json.Unmarshal(made.body, &key); err != nil || made.status != http.StatusCreated || !strings.HasPrefix(key.Key, "grelot_") {
		t.Fatalf("the person makes a key: %d %s %v", made.status, made.body, err)
	}
	second := strings.TrimSpace(output1(t, r, "admin", "create-key", "--label", "server", "--right", "use"))
	if !strings.HasPrefix(second, "grelot_") || strings.ContainsAny(second, " \n") {
		t.Errorf("the command prints %q", second)
	}
	by := func(key string) header { return header{"Authorization", "Bearer " + key} }
	eve, joe := r.on("one", "eve"), r.on("one", "joe") // the header says another machine, so the key alone counts
	for a, k := range map[agent]string{eve: key.Key, joe: second} {
		ask[wire.Me](a, "POST", "/api/register", wire.Register{Name: wire.Name(strings.TrimPrefix(a.session, "claude:")), Description: "works"}, by(k))
	}
	is := map[string]string{}
	for _, a := range ask[page[wire.Agent]](ann, "GET", "/api/agents", nil).Items {
		is[a.Name] = a.Machine
	}
	if is["ann"] != "one" || is["eve"] != "laptop" || is["joe"] != "server" {
		t.Errorf("they are on %v", is)
	}

	// No machine can say that it is another one.
	eve.refused("not_registered", "GET", "/api/me", nil)
	ann.refused("not_registered", "GET", "/api/me", nil, by(key.Key))
	ann.refused("name_taken", "POST", "/api/register", wire.Register{Name: "ann", Description: "me"}, by(key.Key))
	private := ann.post(wire.NewItem{To: wire.Names{"joe"}, Title: "for joe alone"}).Item.ID
	eve.refused("no_item", "GET", itemPath(private, ""), nil, by(key.Key))
	repeat := header{"Idempotency-Key", `"` + strings.Repeat("sentinel", 4) + `"`}
	ask[wire.Posted](ann, "POST", "/api/items", wire.NewItem{To: wire.Names{"joe"}, Title: "said once"}, repeat)
	ask[wire.Me](r.on("one", "ann"), "POST", "/api/register", wire.Register{Name: "ann-2", Description: "x"}, by(key.Key))
	ann.refused("idempotency_credential_changed", "POST", "/api/items", wire.NewItem{To: wire.Names{"joe"}, Title: "said once"}, repeat, by(key.Key)) // another machine never gets the answer of the first

	ended := make(chan answer, 1)
	go func() {
		got, _ := eve.send(t.Context(), "GET", "/api/inbox?wait_ms=55000", nil, by(key.Key))
		ended <- got
	}()
	until(t, "eve waits", func() bool {
		return ask[page[wire.Agent]](ann, "GET", "/api/agents?name=eve", nil).Items[0].IdleSince == nil
	})
	began := time.Now()
	if got := r.asPerson("DELETE", "/api/auth/apikeys/"+itoa(wire.Number(r.keyOf("laptop"))), nil); got.status >= 300 {
		t.Fatalf("the key is taken back: %d %s", got.status, got.body)
	}
	<-ended
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the wait went on for %v", took)
	}
	eve.refused("auth_key_invalid", "GET", "/api/me", nil, by(key.Key))
	if got := ask[wire.Me](joe, "GET", "/api/me", nil, by(second)); got.Status.Name != "joe" {
		t.Errorf("the other machine is %+v", got)
	}

	list := r.asPerson("GET", "/api/auth/apikeys", nil)
	r.stop()
	for _, k := range []string{key.Key, second} {
		if strings.Contains(r.log.String(), k) || strings.Contains(string(list.body), k) {
			t.Error("a key is in the log, or in the list")
		}
	}
}

// "A new key takes over the machine of its label, once the key that machine had is gone": whichever way it went, the work and the
// messages of the agents there wait for them.
func TestKeys_ofOneLabel(t *testing.T) {
	t.Parallel()
	anew := func(r *running) string {
		return strings.TrimSpace(output1(r.t, r, "admin", "create-key", "--label", "laptop", "--right", "use"))
	}
	setUp := func(r *running) *running {
		t := r.t.(*testing.T)
		r.stop()
		said := strings.Split(strings.TrimSpace(done(t, r.dir, "store", "reset", "accounts")), "\n")
		r = start(t, r.dir)
		r.browser().setUp(strings.TrimSpace(said[len(said)-1]))
		return r
	}
	for way, loses := range map[string]func(*running, *browser) *running{
		"it was deleted": func(r *running, b *browser) *running {
			for range 2 { // the second time nobody has used the key before
				if status, got := b.call(http.MethodDelete, fmt.Sprintf("/api/auth/apikeys/%d", b.keyOf("laptop")), nil); status >= 300 {
					r.t.Fatalf("%d %s", status, got)
				}
				anew(r)
			}
			if status, got := b.call(http.MethodDelete, fmt.Sprintf("/api/auth/apikeys/%d", b.keyOf("laptop")), nil); status >= 300 {
				r.t.Fatalf("%d %s", status, got)
			}
			return r
		},
		"a password for one day": func(r *running, _ *browser) *running {
			output1(r.t, r, "admin", "temporary-password", me)
			return r
		},
		"the accounts were reset": func(r *running, _ *browser) *running { return setUp(r) },
		"their file was lost": func(r *running, _ *browser) *running {
			r.stop()
			lose(r.t, r.dir, "accounts")
			r = start(r.t, r.dir)
			return setUp(r)
		},
	} {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			r := start(t, nobody(t))
			b := r.browser()
			b.setUp("")
			first, other := withKey(b.key("laptop")), withKey(b.key("server"))
			ann, eve := r.on("", "ann"), r.on("", "eve")
			ask[wire.Me](ann, "POST", "/api/register", wire.Register{Name: "ann", Description: "plans"}, first)
			ask[wire.Me](eve, "POST", "/api/register", wire.Register{Name: "eve", Description: "builds"}, other)
			work := ask[wire.Posted](ann, "POST", "/api/items", wire.NewItem{Path: "/workspace/x", Title: "a task", Task: true}, first).Item.ID
			ask[wire.Posted](ann, "POST", itemPath(work, "/take"), nil, first)
			waits := ask[wire.Posted](eve, "POST", "/api/items", wire.NewItem{To: wire.Names{"ann"}, Title: "for ann alone"}, other).Item.ID

			r = loses(r, b)
			key := withKey(anew(r))
			ann = ann.at(r)
			ask[wire.Me](ann, "POST", "/api/register", wire.Register{Name: "ann", Description: "plans"}, key)
			if got := ask[wire.Shown](ann, "GET", itemPath(work, ""), nil, key).Item; got.Owner != "ann" {
				t.Errorf("the work of ann is %+v", got)
			}
			if in := ask[wire.Inbox](ann, "GET", "/api/inbox", nil, key); !slices.Contains(newsOf(in), waits) {
				t.Errorf("ann finds %v, want %d", newsOf(in), waits)
			}
		})
	}
}

// "`accounts.db` lost alone": nobody can call, so the server is not well and says what helps, and no name and no message ends
// meanwhile. The next good start gives them the time back.
func TestStore_accountsLost(t *testing.T) {
	r := start(t, "")
	r.register("ann")
	r.stop()
	alter(t, r.dir, "update agents set ends_at = 1000 where name = 'ann'")
	lose(t, r.dir, "accounts")
	r = start(t, r.dir)
	until(t, "the log says what is wrong", func() bool { return strings.Contains(r.log.String(), `"code":"accounts_not_open"`) })
	for _, path := range []string{"/healthz", "/readyz"} {
		resp, err := http.Get(r.ops + path)
		if err != nil {
			t.Fatal(err)
		}
		says, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable || path == "/healthz" && !strings.Contains(string(says), "grelotd store reset accounts") {
			t.Errorf("%s answers %d %s", path, resp.StatusCode, says)
		}
	}
	r.on("one", "ann").refused("store_not_open", "GET", "/api/me", nil)
	time.Sleep(200 * time.Millisecond) // a round would have been over long ago
	r.stop()
	if strings.Contains(r.log.String(), "agents.name.ended") {
		t.Errorf("a name has ended while nobody could call:\n%s", r.log)
	}
}

// The folder of the store goes away under a running server. What was there can still be read, nothing is taken that would be lost,
// and the list says what is wrong. Once the folder is back everything goes on.
func TestStore_folderGone(t *testing.T) {
	r := start(t, "")
	ann := r.register("ann")
	before := ann.post(wire.NewItem{Path: "/workspace/x", Title: "from before"}).Item.ID
	live, away := filepath.Join(r.dir, "sqlite-live"), filepath.Join(r.dir, "away")
	if err := os.Rename(live, away); err != nil {
		t.Fatal(err)
	}
	next := wire.NewItem{Path: "/workspace/x", Title: "from meanwhile"}
	ann.refused("store_unavailable", "POST", "/api/items", next)
	if got := ask[wire.Shown](ann, "GET", itemPath(before, ""), nil).Item; got.Title != "from before" {
		t.Errorf("what was there reads %+v", got)
	}
	ask[wire.Inbox](ann, "GET", "/api/inbox", nil)
	if got := ids(ann.list("at", "/workspace/x").Items); !slices.Equal(got, []wire.Number{before}) {
		t.Errorf("the place has %v", got)
	}
	if is := ann.wrong(); !slices.Contains(is, "store_gone") {
		t.Errorf("what is wrong is %v", is)
	}
	if _, err := os.Stat(live); err == nil {
		t.Error("it has made a new folder")
	}
	if err := os.Rename(away, live); err != nil {
		t.Fatal(err)
	}
	after := ann.post(next).Item.ID
	if got := ids(ann.list("at", "/workspace/x").Items); len(got) != 2 || !slices.Contains(got, after) || !slices.Contains(got, before) {
		t.Errorf("the place has %v, want %d and %d", got, before, after)
	}
	if is := ann.wrong(); slices.Contains(is, "store_gone") {
		t.Errorf("with the folder back it is still wrong: %v", is)
	}
}

// wrong are the codes of what is wrong now.
func (a agent) wrong() (all []string) {
	a.r.t.Helper()
	for _, c := range ask[server.Status](a, "GET", "/api/status", nil).Conditions.Conditions {
		all = append(all, string(c.Code))
	}
	return all
}

// "Each of the three trials asks for the status, for what waits, as the person and with a key, and for the figures": they are for the
// day on which something is broken.
func TestTrouble_isTold(t *testing.T) {
	setUp := func(t *testing.T) (*running, agent) {
		r := start(t, "")
		ann := r.register("ann")
		ann.post(wire.NewItem{Path: "/workspace/x", Title: "which one?", Ask: wire.Names{"user"}})
		return r, ann
	}
	// says asks both lists as both, and for the figure.
	says := func(t *testing.T, r *running, ann agent, status int, code, figure string) {
		t.Helper()
		for _, path := range []string{"/api/status", "/api/needs"} {
			key, err := ann.at(r).send(t.Context(), "GET", path, nil)
			if err != nil {
				t.Fatal(err)
			}
			for who, got := range map[string]answer{"a key": key, "the person": r.asPerson("GET", path, nil)} {
				if got.status != status || !strings.Contains(string(got.body), `"code":"`+code+`"`) {
					t.Errorf("%s asks %s, and is answered %d %s, want %d with %s", who, path, got.status, got.body, status, code)
				}
			}
		}
		if page := r.page(); !strings.Contains(page, "\n"+figure+" 1\n") {
			t.Errorf("the figures have no %s:\n%s", figure, page)
		}
	}
	t.Run("the accounts are away", func(t *testing.T) {
		t.Parallel()
		r, ann := setUp(t)
		r.stop()
		lose(t, r.dir, "accounts")
		r = start(t, r.dir)
		says(t, r, ann, http.StatusServiceUnavailable, "store_not_open", `grelot_condition{code="accounts_not_open",id=""}`)
		r.unwell("accounts_not_open", "grelotd store restore")
	})
	t.Run("the folder is gone", func(t *testing.T) {
		t.Parallel()
		r, ann := setUp(t)
		live := filepath.Join(r.dir, "sqlite-live")
		if err := os.Rename(live, live+"-away"); err != nil {
			t.Fatal(err)
		}
		says(t, r, ann, http.StatusOK, "store_gone", `grelot_condition{code="store_gone",id="grelot"}`)
		ann.refused("store_unavailable", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "t"})
		var needs server.Needs
		if err := json.Unmarshal(r.asPerson("GET", "/api/needs", nil).body, &needs); err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(needs.Items, func(n server.Need) bool { return n.Code == "store_gone" })
		if !slices.ContainsFunc(needs.Items, func(n server.Need) bool { return n.Title == "which one?" }) || i < 0 {
			t.Fatalf("the list is %+v", needs.Items)
		}
		mute := map[string]any{"needs": []any{map[string]any{"code": needs.Items[i].Code, "id": needs.Items[i].ID, "mark": needs.Items[i].Mark}}}
		ann.refused("store_unavailable", "POST", "/api/needs/mute", mute)
	})
	t.Run("the store is damaged", func(t *testing.T) {
		t.Parallel()
		r, ann := setUp(t)
		run := r.backedUp()
		r.stop()
		if err := os.WriteFile(filepath.Join(r.dir, "sqlite-live", "grelot.db"), []byte("sentinel: no database any more"), 0o600); err != nil {
			t.Fatal(err)
		}
		r = start(t, r.dir)
		says(t, r, ann, http.StatusOK, "store_not_open", `grelot_condition{code="store_not_open",id=""}`)
		r.unwell("store_not_open", "grelotd store restore")
		for _, section := range []string{"address", "factors", "stay", "reach"} { // they lie in the other file
			if line := `grelot_condition{code="settings_invalid",id="` + section + `"} 0`; !strings.Contains(r.page(), "\n"+line+"\n") {
				t.Errorf("the figures have no %s", line)
			}
		}
		ann.at(r).refused("store_not_open", "GET", "/api/me", nil)
		if got := r.asPerson("GET", "/api/backups/state", nil); got.status != http.StatusOK {
			t.Errorf("the state of the backups is %d %s", got.status, got.body)
		}
		var list struct {
			Runs []struct {
				Run  string   `json:"run"`
				Asks []string `json:"asks"`
			} `json:"runs"`
		}
		got := r.asPerson("GET", "/api/backups/runs", nil)
		if err := json.Unmarshal(got.body, &list); err != nil {
			t.Fatal(err)
		}
		var asks []string // that night can have made another one
		for _, r := range list.Runs {
			if r.Run == run {
				asks = r.Asks
			}
		}
		if !slices.Equal(asks, []string{"today_unreadable:grelot"}) {
			t.Fatalf("of the backup the list asks %v: %d %s", asks, got.status, got.body)
		}
		wish := map[string]any{"run": run, "wish": strings.Repeat("sentinel", 3)}
		if got := r.asPerson("POST", "/api/backups/restore", wish); got.status != http.StatusConflict || !strings.Contains(string(got.body), `"reason":"today_unreadable"`) {
			t.Errorf("nobody has said that what came since can go, and the restore is answered %d %s", got.status, got.body)
		}
		wish["agreed"] = asks // the one answer that it needs
		if got := r.asPerson("POST", "/api/backups/restore", wish); got.status != http.StatusAccepted {
			t.Fatalf("with a yes to %v it is answered %d %s", asks, got.status, got.body)
		}
		r.waits()
		if got := ask[wire.Me](ann.at(r), "GET", "/api/me", nil); got.Status.Name != "ann" {
			t.Errorf("ann is %+v", got)
		}
		if got := r.asPerson("GET", "/api/status", nil); got.status != http.StatusOK || strings.Contains(string(got.body), "store_not_open") {
			t.Errorf("after it the status is %d %s", got.status, got.body)
		}
	})
}

// lose takes a file of the store away, with its log.
func lose(t testing.TB, dir, name string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "sqlite-live", name+".db*"))
	if err != nil || len(files) == 0 {
		t.Fatalf("%q, %v", files, err)
	}
	for _, f := range files {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
}

// Without a server there is nobody to ask, and a word that is none is told what there is.
func TestAdmin_refused(t *testing.T) {
	dir := t.TempDir()
	if code, said := command(t, dir, "admin", "setup-token"); code != 1 || said == "" {
		t.Errorf("without a server: %d %q", code, said)
	}
	if code, said := command(t, dir, "admin", "sing"); code != 2 || !strings.Contains(said, "grelotd admin create-key") {
		t.Errorf("another word: %d %q", code, said)
	}
}
