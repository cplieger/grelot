//go:build linux

package main_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/wire"
)

// events are the lines of the log that say what somebody or the time did, each as its name and its fields without the time.
func (r *running) events() (all []string) {
	r.t.Helper()
	for line := range strings.Lines(r.log.String()) {
		var f map[string]any
		if err := json.Unmarshal([]byte(line), &f); err != nil {
			r.t.Fatalf("%v in %s", err, line)
		}
		name := fmt.Sprint(f["msg"])
		if area, _, _ := strings.Cut(name, "."); area != "items" && area != "agents" && area != "inbox" && area != "settings" && area != "calls" || name == "items.sweep.done" {
			continue
		}
		if f["level"] != "INFO" {
			r.t.Errorf("%s is said as %v", name, f["level"])
		}
		for _, no := range []string{"msg", "time", "level", "delay_seconds"} {
			delete(f, no)
		}
		b, err := json.Marshal(f) // in the order of the names
		if err != nil {
			r.t.Fatal(err)
		}
		all = append(all, name+" "+string(b))
	}
	return all
}

// Every event has one line, with who, which item and how many, and in the whole log stands not one word that somebody wrote.
func TestLog_events(t *testing.T) {
	t.Parallel()
	const written = "sentinel"
	r := start(t, "")
	next := 0
	said := func(what string, want ...string) {
		t.Helper()
		var got []string
		for deadline := time.Now().Add(20 * time.Second); len(got) < len(want) && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			got = r.events()[next:]
		}
		next += len(got)
		slices.Sort(got) // who is woken can be faster than who has posted
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: the log says\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	quiet := func(what string) {
		t.Helper()
		time.Sleep(50 * time.Millisecond)
		if got := r.events()[next:]; len(got) != 0 {
			t.Errorf("%s: the log says %q, want nothing", what, got)
		}
		next = len(r.events())
	}

	ann, eve := r.register("ann", "/workspace/x"), r.register("eve", "/workspace/x")
	said("two names", `agents.name.began {"agent":"ann","tool":"claude"}`, `agents.name.began {"agent":"eve","tool":"claude"}`)
	ann.register("ann", "/workspace/x")
	ask[wire.Me](ann, "GET", "/api/me", nil)
	ann.list("at", "/workspace/x", "q", written)
	for _, path := range []string{"/api/items/" + written, "/api/items/77", "/wp-login.php", "/api/.env"} {
		if got, err := ann.send(t.Context(), "GET", path, nil); err != nil || got.status < 400 {
			t.Errorf("%s: %d, %v", path, got.status, err)
		}
	}
	for what, path := range map[string]string{"which item a call is about": "/api/items/77", "what a robot tries, for whoever reads the log for that": "/wp-login.php", "that below the calls too": "/api/.env"} {
		until(t, what, func() bool { return strings.Contains(r.log.String(), `"path":"`+path+`"`) })
	}
	until(t, "where a call comes from", func() bool {
		return regexp.MustCompile(`"path":"/wp-login.php",.*"client_ip":"127.0.0.1"`).MatchString(r.log.String())
	})
	quiet("the same session again, and calls that read")

	watching := eve.watch(t.Context(), wire.Wait{StartedAt: time.Now(), WaitMS: 20_000})
	until(t, "eve is watched", func() bool { return ann.watched("eve") })
	m := ann.post(wire.NewItem{Path: "/workspace/x", Title: written, Text: "@eve " + written}).Item.ID
	eve.ends(watching, "")
	said("a message that wakes", `items.item.posted {"agent":"ann","asleep":0,"item_id":1,"kind":"message","path":"/workspace/x","quiet":0,"woken":1}`,
		`agents.agent.woken {"agent":"eve","attempt":"first","item_id":1,"new":1,"via":"watcher"}`)
	eve.reads()
	said("a page that was confirmed", `inbox.page.read {"agent":"eve","items":1}`)
	eve.reads()
	quiet("an empty inbox")
	ann.helper("scout").post(wire.NewItem{Answers: m, Text: written})
	said("an answer of a helper", `items.item.posted {"agent":"ann/scout","answers_id":1,"asleep":1,"item_id":2,"kind":"answer","path":"/workspace/x","quiet":0,"root_id":1,"woken":0}`)
	held := make(chan int, 1)
	go func() {
		got, err := eve.send(t.Context(), "GET", "/api/inbox?wait_ms=20000", nil)
		if err != nil {
			got.status = 0
		}
		held <- got.status
	}()
	until(t, "eve holds its inbox open", func() bool { return ann.watched("eve") })
	time.Sleep(time.Second) // it waits then, and has not only begun
	ann.post(wire.NewItem{To: wire.Names{"eve"}, Title: written})
	if status := <-held; status != http.StatusOK {
		t.Fatalf("the inbox is answered %d", status)
	}
	said("one that comes into an open inbox", `items.item.posted {"agent":"ann","asleep":0,"item_id":3,"kind":"message","quiet":0,"to":["eve"],"woken":1}`,
		`agents.agent.woken {"agent":"eve","attempt":"first","item_id":3,"new":1,"via":"inbox"}`)
	if in := ask[wire.Inbox](eve, "GET", "/api/inbox?wait_ms=1000", nil); len(in.News) == 0 {
		t.Fatal("nothing is new")
	}
	quiet("an inbox with something in it already")
	if held := ask[wire.Held](eve, "POST", "/api/events/hold", wire.EndOfTurn{}); !held.Hold {
		t.Fatal("the turn is not held")
	}
	said("a turn that goes on for it", `agents.agent.woken {"agent":"eve","attempt":"first","item_id":3,"new":1,"via":"hook"}`)

	ann.refused("no_item", "POST", "/api/items", wire.NewItem{Answers: 99, Text: written})
	said("a post to what its author cannot see", `calls.call.refused {"agent":"ann","call":"items.create","code":"no_item","machine":"one"}`)

	call := func(a agent, id wire.Number, what string, body any) {
		t.Helper()
		ask[wire.Posted](a, "POST", itemPath(id, what), body)
	}
	ann.post(wire.NewItem{Path: "/workspace/x", Title: written, Task: true, Inside: wire.Parts{{Word: "a", Title: written, State: "open"}, {Word: "b", Title: written, State: "open"}}})
	said("work with two tasks in it", `items.item.posted {"agent":"ann","asleep":0,"item_id":4,"kind":"work","parts":2,"path":"/workspace/x","quiet":1,"state":"free","woken":0}`)
	key := header{"Idempotency-Key", `"0123456789abcdef0123456789abcdef"`}
	for range 2 {
		ask[wire.Posted](eve, "POST", itemPath(5, "/take"), nil, key)
	}
	said("taken, and sent twice", `items.item.taken {"agent":"eve","asleep":0,"item_id":5,"kind":"work","owner":"eve","path":"/workspace/x","quiet":0,"root_id":4,"state":"taken","woken":0}`)
	call(eve, 5, "/take", nil)
	quiet("what one has already")
	call(eve, 5, "/give", wire.GiveItem{To: "ann"})
	said("given", `items.item.given {"agent":"eve","asleep":1,"item_id":5,"kind":"work","owner":"ann","path":"/workspace/x","quiet":0,"root_id":4,"state":"given","woken":0}`)
	call(ann, 5, "/give", wire.GiveItem{})
	said("given to nobody", `items.item.freed {"agent":"ann","asleep":0,"item_id":5,"kind":"work","path":"/workspace/x","quiet":0,"root_id":4,"state":"free","woken":0}`)
	call(eve, 5, "/done", wire.DoneItem{Result: written})
	said("finished", `items.item.finished {"agent":"eve","asleep":0,"item_id":5,"kind":"work","owner":"eve","path":"/workspace/x","quiet":0,"root_id":4,"state":"done","woken":0}`)
	call(ann, 6, "/drop", wire.DropItem{Why: written})
	said("dropped, and the last in it", `items.item.dropped {"agent":"ann","asleep":0,"finished_ids":[4],"item_id":6,"kind":"work","path":"/workspace/x","quiet":0,"root_id":4,"state":"dropped","woken":0}`)
	call(ann, m, "/drop", wire.DropItem{})
	said("taken back", `items.item.taken_back {"agent":"ann","asleep":0,"item_id":1,"kind":"message","path":"/workspace/x","quiet":0,"woken":1}`)
	d := ann.post(wire.NewItem{Path: "/workspace/x", Title: written, Text: written, Document: true})
	for range 2 {
		ask[wire.Posted](ann, "PUT", itemPath(d.Item.ID, ""), wire.ChangeItem{Text: new(wire.Text(written + " two"))}, ifMatch(d.Tag), key, header{"Idempotency-Key", ""})
	}
	said("a document, changed once and sent twice", `items.item.posted {"agent":"ann","asleep":0,"item_id":7,"kind":"document","owner":"ann","path":"/workspace/x","quiet":1,"woken":0}`,
		`items.item.changed {"agent":"ann","asleep":0,"item_id":7,"kind":"document","owner":"ann","path":"/workspace/x","quiet":0,"woken":0}`)
	ann.post(wire.NewItem{Path: "/workspace/x", Title: written, Ask: wire.Names{"eve"}, Choices: wire.Choices{"sentinel-yes", "sentinel-no"}})
	eve.post(wire.NewItem{Answers: 8, Choice: "sentinel-yes", Text: written})
	said("a vote and its answer", `items.item.posted {"agent":"ann","asleep":0,"item_id":8,"kind":"question","path":"/workspace/x","quiet":0,"woken":1}`,
		`items.item.posted {"agent":"eve","answers_id":8,"asleep":1,"item_id":9,"kind":"answer","path":"/workspace/x","quiet":1,"root_id":8,"woken":0}`)

	general := func(v string) (answer, error) {
		tag := ask[struct {
			Value   json.RawMessage `json:"value"`
			Tag     string          `json:"tag"`
			Secrets json.RawMessage `json:"secrets"`
			Saved   json.RawMessage `json:"saved"`
		}](ann, "GET", "/api/settings/general", nil).Tag
		return ann.send(t.Context(), "PUT", "/api/settings/general", json.RawMessage(`{"value":{"time_zone":"`+v+`"}}`), ifMatch(tag))
	}
	for v, status := range map[string]int{"Europe/Paris": http.StatusOK, "sentinel/zone": http.StatusBadRequest} {
		if got, err := general(v); err != nil || got.status != status {
			t.Fatalf("%s: %d %s, %v", v, got.status, got.body, err)
		}
	}
	said("a setting, and one that is refused", `settings.section.saved {"by":"@ann on one","fields":["time_zone"],"section":"general"}`)

	ask[wire.Me](eve, "POST", "/api/me/change", wire.ChangeMe{Name: "zoe", Description: written})
	said("a new name", `agents.name.changed {"agent":"zoe","was":"eve"}`)
	call(eve, 5, "/take", nil)
	ask[wire.Gone](eve, "POST", "/api/me/leave", nil)
	next++ // the taking
	said("a name that ends, with its work", `agents.name.ended {"agent":"zoe","freed_ids":[5]}`)
	eve.register("zoe")
	said("and comes back", `agents.name.came_back {"agent":"zoe","moved":false}`)
	var burst []string
	for range 40 {
		got, err := eve.send(t.Context(), "POST", "/api/items", wire.NewItem{Path: "/workspace/y", Title: written})
		if err != nil || got.status != http.StatusCreated {
			break
		}
		burst = append(burst, fmt.Sprintf(`items.item.posted {"agent":"zoe","asleep":0,"item_id":%d,"kind":"message","path":"/workspace/y","quiet":0,"woken":0}`, read[wire.Posted](t, got.body).Item.ID))
	}
	if len(burst) < 20 {
		t.Errorf("only %d of the posts went through", len(burst))
	}
	said("many posts, and one too many", append(burst, `calls.call.refused {"agent":"zoe","call":"items.create","code":"too_many_posts","machine":"one"}`)...)
	before := r.log.String()
	r.stop()

	// What the time brings.
	hours := func(n int) int64 { return time.Now().Add(-time.Duration(n) * time.Hour).UnixMilli() }
	alter(t, r.dir, "update agents set ends_at = ? where name = 'zoe'", hours(1))
	alter(t, r.dir, "update items set free_at = ?1, ready_at = ?1 where id = 5", hours(1))
	alter(t, r.dir, "update items set closes_at = ?, closed_at = null where id = 8", hours(1))
	r = start(t, r.dir)
	next = 0
	said("an hour later", `agents.name.ended {"agent":"zoe","freed_ids":[]}`, `items.question.ended {"item_id":8}`, `items.work.offered {"item_ids":[5],"told":0}`)
	r.stop()
	before += r.log.String()
	alter(t, r.dir, "update items set free_at = iif(free_at is null, null, ?1), rests_at = iif(rests_at is null, null, ?1) where root = 4", hours(24*4))
	r = start(t, r.dir)
	next = 0
	said("days later", `items.work.called_out {"item_id":4,"told":1}`)
	r.stop()
	before += r.log.String()
	alter(t, r.dir, "update items set called_at = ? where id = 4", hours(24*4))
	r = start(t, r.dir)
	next = 0
	said("and nobody took it", `items.work.put_to_user {"item_id":4}`)
	r.stop()
	if all := before + r.log.String(); strings.Contains(all, written) {
		for line := range strings.Lines(all) {
			if strings.Contains(line, written) {
				t.Errorf("the log has words of somebody: %s", line)
			}
		}
	}
}
