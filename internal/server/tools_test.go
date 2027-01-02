//go:build linux

package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/go/webhook"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/people/peopletest"
	"github.com/cplieger/grelot/internal/transport"
	"github.com/cplieger/grelot/internal/wire"
)

// connected runs a test in a bubble of its own time, with a connection to a stand-in for marotte.
func connected(t *testing.T, name string, test func(*testing.T, *lab, *marotte)) {
	t.Helper()
	m := newMarotte(t) // outside, for the clock of the bubble stands while a call is under way
	minutes(t, name, func(l *lab) {
		l.connects(m)
		test(l.t, l, m)
		if text := l.log.String(); strings.Contains(text, keyOfMarotte) || strings.Contains(text, "/notify") {
			t.Errorf("the log says too much:\n%s", text)
		}
	})
}

func (l *lab) connects(m *marotte) {
	l.t.Helper()
	say[Connection](l, userName, "POST", "/api/connections/add", l.saving(m.URL, keyOfMarotte))
}

// next is the next thing that it is sent, with when that was.
func (m *marotte) next(t *testing.T) noted {
	t.Helper()
	for range 24 * 60 * 60 {
		select {
		case n := <-m.got:
			n.at = time.Now()
			return n
		default:
			time.Sleep(time.Second)
		}
	}
	t.Fatal("nothing is sent")
	return noted{}
}

// quiet is an error when it is sent something within a time.
func (m *marotte) quiet(t *testing.T, long time.Duration) {
	t.Helper()
	time.Sleep(long)
	select {
	case n := <-m.got:
		t.Errorf("it is sent %+v", n)
	default:
	}
}

func (l *lab) wrong(t *testing.T) (codes []string) {
	t.Helper()
	all, err := l.Conditions(t.Context())
	if err != nil {
		t.Error(err)
	}
	for _, c := range all {
		if c.Unhealthy {
			t.Errorf("%+v turns the server red", c)
		}
		codes = append(codes, c.Code+" "+c.ID)
	}
	return codes
}

func TestTools(t *testing.T) {
	connected(t, "what is new goes to the tool once until the inbox is read", func(t *testing.T, l *lab, m *marotte) {
		l.send()
		first := m.next(t)
		if first.path != "/api/sessions/eve/notify" || first.key != "Bearer "+keyOfMarotte || !strings.Contains(first.text, ": 1 new, 1 waking; run grelot inbox") || transport.WakeOf(first.text) == "" {
			t.Errorf("%+v", first)
		}
		l.send()
		m.quiet(t, 3*time.Minute)
		if l.idle("eve") {
			t.Error("its agent counts as one that nothing wakes")
		}
		page := say[wire.Inbox](l, "eve", "GET", "/api/inbox", nil).Page
		say[wire.Said](l, "eve", "POST", "/api/inbox/read", wire.Read{Page: wire.Mark(page)})
		l.send()
		if second := m.next(t); second.id == first.id || second.path != first.path {
			t.Errorf("the second is %+v after %+v", second, first)
		}
		if n := strings.Count(l.log.String(), `"via":"push"`); n != 2 {
			t.Errorf("the log has %d wakes:\n%s", n, l.log)
		}
	})
	for wait, want := range map[string]time.Duration{
		"": 15 * time.Second, "7": 7 * time.Second, "1": 5 * time.Second, "soon": 15 * time.Second, "3600": time.Minute, "Fri, 31 Dec 9999 23:59:59 GMT": time.Minute,
	} {
		connected(t, "a tool that is busy and says to wait for "+wait, func(t *testing.T, l *lab, m *marotte) {
			m.says(http.StatusServiceUnavailable, wait)
			l.send()
			first, second := m.next(t), m.next(t)
			if got := second.at.Sub(first.at); got < want || got > want+time.Second || first.id != second.id {
				t.Errorf("once more after %v, want %v: %+v, %+v", got, want, first, second)
			}
		})
	}
	connected(t, "a tool that is away for long, and comes back", func(t *testing.T, l *lab, m *marotte) {
		m.says(http.StatusServiceUnavailable, "")
		l.send()
		time.Sleep(time.Minute)
		if got := l.wrong(t); len(got) != 0 || l.idle("eve") {
			t.Errorf("after a minute %v is wrong", got)
		}
		time.Sleep(4 * time.Minute)
		if got := l.wrong(t); !slices.Equal(got, []string{condConnectionFailing + " chats"}) || !l.idle("eve") {
			t.Errorf("after five minutes %v is wrong, and nothing wakes eve: %t", got, l.idle("eve"))
		}
		m.says(http.StatusAccepted, "")
		time.Sleep(time.Minute)
		if got := l.wrong(t); len(got) != 0 || l.idle("eve") {
			t.Errorf("once it is back %v is wrong, and nothing wakes eve: %t", got, l.idle("eve"))
		}
	})
	connected(t, "a session that the tool does not know", func(t *testing.T, l *lab, m *marotte) {
		m.says(http.StatusNotFound, "")
		l.send()
		m.next(t)
		m.quiet(t, time.Hour)
		if got := l.wrong(t); len(got) != 0 || !l.idle("eve") {
			t.Errorf("%v is wrong, and nothing wakes eve: %t", got, l.idle("eve"))
		}
		m.says(http.StatusAccepted, "")
		l.report("eve", wire.SessionStarted)
		m.next(t)
		if time.Sleep(time.Minute); l.idle("eve") {
			t.Error("nothing wakes eve once its session is there")
		}
	})
	connected(t, "a tool that sends elsewhere", func(t *testing.T, l *lab, m *marotte) {
		m.answer.Store(new(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, m.URL+"/elsewhere", http.StatusTemporaryRedirect)
		})))
		l.send()
		m.next(t)
		m.quiet(t, time.Hour)
		if got := l.wrong(t); !slices.Equal(got, []string{condConnectionFailing + " chats"}) {
			t.Errorf("%v is wrong", got)
		}
	})
	connected(t, "a refused key", func(t *testing.T, l *lab, m *marotte) {
		m.says(http.StatusUnauthorized, "")
		l.send()
		first, second := m.next(t), m.next(t)
		if got := l.wrong(t); !slices.Equal(got, []string{condConnectionRefused + " chats"}) {
			t.Errorf("%v is wrong", got)
		}
		third := m.next(t)
		if a, b := second.at.Sub(first.at).Round(time.Minute), third.at.Sub(second.at).Round(time.Minute); a != 5*time.Minute || b != 30*time.Minute {
			t.Errorf("once more after %v and %v", a, b)
		}
		m.quiet(t, 3*time.Hour)
		is := say[Connections](l, userName, "GET", "/api/connections", nil).Connections[0]
		if got := l.wrong(t); is.OffAt == nil || is.OffStatus != http.StatusUnauthorized || !slices.Equal(got, []string{condConnectionRefused + " chats"}) {
			t.Errorf("%+v, %v is wrong", is, got)
		}
		page := say[wire.Inbox](l, "eve", "GET", "/api/inbox", nil).Page
		say[wire.Said](l, "eve", "POST", "/api/inbox/read", wire.Read{Page: wire.Mark(page)})
		l.report("eve", wire.SessionStarted) // and nothing is due that would show it
		if time.Sleep(time.Minute); !l.idle("eve") {
			t.Error("eve begins again and counts as one that can be woken")
		}
		m.says(http.StatusAccepted, "")
		test := l.saving("", "")
		delete(test, "name")
		delete(test, "active")
		test["agent"], test["connection"] = "eve", is.ID
		say[Tested](l, userName, "POST", "/api/connections/test", test)
		m.next(t)
		l.send()
		if got := m.next(t); transport.WakeOf(got.text) == "" {
			t.Errorf("after the test it is sent %+v", got)
		}
		if got := l.wrong(t); len(got) != 0 {
			t.Errorf("%v is still wrong", got)
		}
	})
	connected(t, "a watcher beside the tool", func(t *testing.T, l *lab, m *marotte) {
		m.says(http.StatusServiceUnavailable, "60")
		began, woken := time.Now(), l.watch()
		l.send()
		m.next(t)
		after(t, began, woken, 0)
		m.quiet(t, 10*time.Minute)
		m.says(http.StatusAccepted, "")
		say[wire.Inbox](l, "eve", "GET", "/api/inbox?again=true", nil)
		page := say[wire.Inbox](l, "eve", "GET", "/api/inbox", nil).Page
		say[wire.Said](l, "eve", "POST", "/api/inbox/read", wire.Read{Page: wire.Mark(page)})
		ended := make(chan string, 1)
		l.watchers.Go(func() {
			for {
				w := httptest.NewRecorder()
				if l.Handler().ServeHTTP(w, l.request("eve", "POST", "/api/events/wait", l.asks(holds))); w.Code != http.StatusOK {
					ended <- fmt.Sprintln(w.Code, w.Body)
					return
				}
			}
		})
		l.send()
		took := m.next(t).at
		if why := <-ended; !strings.Contains(why, `"code":"pushed"`) || time.Since(took).Round(10*time.Second) != pushSettles {
			t.Errorf("after %v: %s", time.Since(took), why)
		}
	})
	connected(t, "a turn that runs", func(t *testing.T, l *lab, m *marotte) {
		l.begins()
		l.send()
		m.quiet(t, 2*time.Minute)
		l.report("eve", wire.TurnEnded)
		m.next(t)
	})
	connected(t, "a session that has ended", func(t *testing.T, l *lab, m *marotte) {
		l.report("eve", wire.SessionEnded)
		l.send()
		m.quiet(t, time.Hour)
		if !l.idle("eve") {
			t.Error("eve counts as one that can be woken")
		}
		l.report("eve", wire.SessionStarted)
		m.next(t)
	})
	connected(t, "a connection that is taken away", func(t *testing.T, l *lab, m *marotte) {
		say[wire.Said](l, userName, "DELETE", "/api/connections/1", nil)
		l.send()
		m.quiet(t, 5*time.Minute)
		if !l.idle("eve") {
			t.Error("eve counts as one that can be woken")
		}
	})
}

// A tool can run on the machine of the server, as with the network of the host.
func TestTools_ownMachine(t *testing.T) {
	m := newMarotte(t)
	_, port, err := net.SplitHostPort(m.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"127.0.0.1", "localhost"} {
		t.Run(host, func(t *testing.T) {
			l := newLab(t)
			defer l.end()
			l.register("ann", "eve")
			say[Connection](l, userName, "POST", "/api/connections/add", l.saving("http://"+host+":"+port, keyOfMarotte))
			l.send()
			if got := <-m.got; got.path != "/api/sessions/eve/notify" || transport.WakeOf(got.text) == "" {
				t.Errorf("%+v", got)
			}
		})
	}
}

// "A stop of the server cuts a send short; the next start sends what is due, with the same ID."
func TestTools_stop(t *testing.T) {
	dir, m := t.TempDir(), newMarotte(t)
	l := newLabIn(t, dir, false)
	l.register("ann", "eve")
	l.connects(m)
	left := make(chan struct{})
	m.answer.Store(new(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done(); close(left) })))
	l.send()
	first := <-m.got
	l.end()
	<-left
	m.says(http.StatusAccepted, "")
	l = newLabIn(t, dir, false)
	defer l.end()
	l.tools.look()
	if second := <-m.got; second.id != first.id {
		t.Errorf("sent %+v, and %+v after the start", first, second)
	}
}

// "A message that waited is looked at again before it goes out": a turn begins while eve waits behind two others.
func TestTools_waited(t *testing.T) {
	connected(t, "a turn that has begun since", func(t *testing.T, l *lab, m *marotte) {
		synctest.Wait()
		free := make(chan struct{})
		for range 2 { // a connection sends two at a time
			l.watchers.Go(func() {
				_ = l.tools.get(1).key.Call(t.Context(), callgate.Background, func(context.Context) error { <-free; return nil })
			})
		}
		synctest.Wait()
		l.send()
		synctest.Wait() // there is nothing left for eve but to wait for one of the two
		l.begins()
		close(free)
		m.quiet(t, time.Minute)
		l.report("eve", wire.TurnEnded)
		if n := m.next(t); n.path != "/api/sessions/eve/notify" {
			t.Errorf("after the turn it is sent %+v", n)
		}
	})
}

// An agent that leaves while its tool gives no answer holds up no other.
func TestTools_leaves(t *testing.T) {
	connected(t, "in the middle of a try", func(t *testing.T, l *lab, m *marotte) {
		l.register("joe")
		m.answer.Store(new(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })))
		l.send()
		<-m.got
		say[wire.Gone](l, "eve", "POST", "/api/me/leave", nil)
		synctest.Wait() // its try is over
		m.says(http.StatusAccepted, "")
		began := time.Now()
		say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{To: wire.Names{"joe"}, Title: "a title"})
		if got := m.next(t).at.Sub(began); got >= askSoonest {
			t.Errorf("joe is woken after %v", got)
		}
	})
}

// "A tool that gives no answer holds nobody up": each watcher has the wake once the first two tries are over.
func TestTools_hangs(t *testing.T) {
	t.Parallel()
	m := newMarotte(t)
	l := newLab(t)
	defer l.end()
	m.answer.Store(new(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })))
	l.register("ann")
	l.connects(m)
	var names wire.Names
	woken := make(chan time.Duration, 8)
	began := time.Now()
	for i := range 8 {
		name := fmt.Sprintf("agent-%d", i)
		l.register(name)
		names = append(names, wire.Name(name))
		l.watchers.Go(func() {
			if got := say[wire.Waited](l, name, "POST", "/api/events/wait", l.asks(holds)); got.Wake == "" {
				t.Errorf("%s is not woken", name)
			}
			woken <- time.Since(began)
		})
	}
	say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{To: names, Title: "a title"})
	for range names {
		if after := <-woken; after > webhook.SendTimeout+5*time.Second {
			t.Errorf("a watcher is woken after %v", after)
		}
	}
}

// "A saved key goes only to the server it was saved for", also when the file of the tool is another one since.
func TestTools_otherServer(t *testing.T) {
	m, other := newMarotte(t), newMarotte(t)
	l := newLab(t)
	defer l.end()
	l.register("ann", "eve")
	file := func(field string) { // the file has two addresses, and says to which one it sends
		t.Helper()
		text := `{"version":1,"name":"mine","fields":[{"id":"here","kind":"address","name":"Here","needed":true},{"id":"there","kind":"address","name":"There","needed":true},{"id":"key","kind":"secret","name":"Key","needed":true},{"id":"session","kind":"line","name":"Session","needed":true}],"request":{"address":"{{my.` + field + `}}/api/sessions/{{my.session}}/notify","headers":{"Authorization":"Bearer {{my.key}}"},"body":{"text":"{{text}}","dedupe_key":"{{id}}"}}}`
		if err := errors.Join(os.MkdirAll(l.templates.dir, 0o700), os.WriteFile(filepath.Join(l.templates.dir, "mine.json"), []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	file("here")
	if _, ok := l.templates.load(t.Context()).Get("mine"); !ok {
		t.Fatalf("the file is broken: %+v", *l.templates.broken.Load())
	}
	body := l.saving("", "")
	body["template"], body["values"] = "mine", map[string]string{"here": m.URL, "there": other.URL, "key": keyOfMarotte}
	if made := say[Connection](l, userName, "POST", "/api/connections/add", body); made.Server != m.URL {
		t.Errorf("it goes to %q, want %q", made.Server, m.URL)
	}
	l.send()
	<-m.got
	page := say[wire.Inbox](l, "eve", "GET", "/api/inbox", nil).Page
	say[wire.Said](l, "eve", "POST", "/api/inbox/read", wire.Read{Page: wire.Mark(page)})
	file("there")
	l.tools.look()
	why := ""
	for range 100 {
		is, err := l.Conditions(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if i := slices.IndexFunc(is, func(c health.Condition) bool { return c.Code == condConnectionFailing && c.ID == "chats" }); i >= 0 {
			why, _ = is[i].Facts.Text(labelReason)
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if why != otherServer {
		t.Fatalf("the connection says %q", why)
	}
	l.send()
	select {
	case n := <-other.got:
		t.Errorf("the other server is sent %+v", n)
	case <-time.After(300 * time.Millisecond):
	}
	body["values"] = map[string]string{}
	put := func(cookie *http.Cookie) *httptest.ResponseRecorder {
		r := l.request(userName, "PUT", "/api/connections/1", body)
		r.Header.Set("If-Match", `"1"`)
		r.Header.Del("Cookie")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		l.Handler().ServeHTTP(w, r)
		return w
	}
	accounts, err := l.on.files.DB(people.FileName)
	if err != nil {
		t.Fatal(err)
	}
	if w := put(peopletest.SignedIn(t, accounts, "long ago", time.Now().Add(-72*time.Hour))); w.Code != http.StatusForbidden {
		t.Errorf("long signed in: %d %s", w.Code, w.Body)
	}
	undo := storetest.RefuseSaves(t, accounts, errors.New("a sentinel of the test"))
	if w := put(l.cookie()); w.Code < http.StatusInternalServerError || l.toolServer(t) != m.URL {
		t.Errorf("it is saved without its line in the security log: %d %s", w.Code, w.Body)
	}
	undo()
	if w := put(l.cookie()); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if n := <-other.got; n.key != "Bearer "+keyOfMarotte {
		t.Errorf("once it is saved again it is sent %+v", n)
	}
	w := httptest.NewRecorder()
	l.Handler().ServeHTTP(w, l.request(userName, "GET", "/api/auth/security-log", nil))
	if log := w.Body.String(); !strings.Contains(log, "grelot.connections.retargeted") || !strings.Contains(log, other.URL) || strings.Contains(log, "/notify") || strings.Contains(log, keyOfMarotte) {
		t.Errorf("the security log is %s", log)
	}
}

func (l *lab) toolServer(t *testing.T) string {
	t.Helper()
	c, err := l.store.Connection(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	return c.Server
}

// One tool that never answers holds up no other, and all that a tool serves are woken.
func TestTools_many(t *testing.T) {
	l := newLab(t)
	defer l.end()
	slow, quick := newMarotte(t), newMarotte(t)
	slow.answer.Store(new(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })))
	l.connects(quick)
	other := l.saving(slow.URL, keyOfMarotte)
	other["name"], other["key"] = "slow", l.numberOf("two")
	say[Connection](l, userName, "POST", "/api/connections/add", other)
	l.register("ann")
	w := httptest.NewRecorder()
	l.Handler().ServeHTTP(w, from(l.request("far", "POST", "/api/register", wire.Register{Name: "far", Description: "works"}), "two"))
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	names := wire.Names{"far"}
	for i := range 99 { // with "far" as many as one can send to
		name := fmt.Sprintf("agent-%d", i)
		l.register(name)
		names = append(names, wire.Name(name))
	}
	say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{To: names, Title: "a title"})
	woken := map[string]bool{}
	for range 99 {
		woken[(<-quick.got).path] = true
	}
	if len(woken) != 99 {
		t.Errorf("%d are woken", len(woken))
	}
}
