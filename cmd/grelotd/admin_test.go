//go:build linux

package main_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/people/peopletest"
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
	var list []struct {
		ID    int64  `json:"id"`
		Label string `json:"label"`
	}
	got := r.asPerson("GET", "/api/auth/apikeys", nil)
	if err := json.Unmarshal(got.body, &list); err != nil {
		r.t.Fatalf("%v in %s", err, got.body)
	}
	for _, k := range list {
		if k.Label == machine {
			return k.ID
		}
	}
	r.t.Fatalf("no key of %s in %s", machine, got.body)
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
	mine := ask[wire.Posted](ann, "POST", "/api/items", wire.NewItem{To: wire.Names{"joe"}, Title: "said once"}, repeat)
	ask[wire.Me](r.on("one", "ann"), "POST", "/api/register", wire.Register{Name: "ann-2", Description: "x"}, by(key.Key))
	if again := ask[wire.Posted](ann, "POST", "/api/items", wire.NewItem{To: wire.Names{"joe"}, Title: "said once"}, repeat, by(key.Key)); again.Item.ID == mine.Item.ID {
		t.Error("the repeat of another machine gets the answer of the first")
	}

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
