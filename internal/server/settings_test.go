//go:build linux

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/storewire/backupapi"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/people/peopletest"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// newSettingsLab has a session "user" that is the person.
func newSettingsLab(t *testing.T) *lab {
	t.Helper()
	l := newLab(t)
	return l
}

type sent[T any] struct {
	Value T `json:"value"`
}

func section[T any](l *lab, name string) settingsapi.View[T] {
	l.t.Helper()
	return say[settingsapi.View[T]](l, "user", "GET", "/api/settings/"+name, nil)
}

// save sends a section as somebody has it before them.
func save[T any](l *lab, who, name, tag string, v T) *httptest.ResponseRecorder {
	l.t.Helper()
	w := httptest.NewRecorder()
	l.Handler().ServeHTTP(w, saveOf(l, who, name, tag, v))
	return w
}

func saveOf[T any](l *lab, who, name, tag string, v T) *http.Request {
	l.t.Helper()
	r := l.request(who, "PUT", "/api/settings/"+name, sent[T]{v})
	r.Header.Set("If-Match", `"`+tag+`"`)
	return r
}

// longAgo makes a call of the person with a sign-in of an hour ago.
func (l *lab) longAgo(r *http.Request) *httptest.ResponseRecorder {
	l.t.Helper()
	db, err := l.on.files.DB(people.FileName)
	if err != nil {
		l.t.Fatal(err)
	}
	r.Header.Del("Cookie")
	r.AddCookie(peopletest.SignedIn(l.t, db, "an hour ago", time.Now().Add(-time.Hour)))
	w := httptest.NewRecorder()
	l.Handler().ServeHTTP(w, r)
	return w
}

func saves[T any](l *lab, who, name string, v T) *httptest.ResponseRecorder {
	l.t.Helper()
	return save(l, who, name, section[T](l, name).Tag, v)
}

// at says which fields an answer refuses, each with its code.
func at(t *testing.T, w *httptest.ResponseRecorder) (all []string) {
	t.Helper()
	e, err := httpwire.DecodeEnvelope(w.Body.Bytes())
	if err != nil || w.Code < 400 {
		t.Fatalf("%d %v: %s", w.Code, err, w.Body)
	}
	for _, f := range e.Fields {
		all = append(all, f.Path+" "+string(f.Code))
	}
	slices.Sort(all)
	return all
}

func (l *lab) settingsCases() (all []httpwiretest.Case) {
	put := func(name string, v any) {
		tag := section[json.RawMessage](l, name).Tag
		r := l.request("user", "PUT", "/api/settings/"+name, sent[any]{v})
		r.Header.Set("If-Match", `"`+tag+`"`)
		row := "settings." + name
		all = append(all, httpwiretest.Case{Row: row + ".get", Request: l.request("ann", "GET", "/api/settings/"+name, nil)},
			httpwiretest.Case{Row: row + ".save.check", Request: l.request("ann", "POST", "/api/settings/"+name+"/check", sent[any]{v})}, httpwiretest.Case{Row: row + ".save", Request: r})
	}
	confirm := l.request("user", "POST", "/api/settings/confirm", nil)
	confirm.Header.Set("If-Match", `"`+say[settingsapi.Sections](l, "user", "GET", "/api/settings/sections", nil).Tag+`"`)
	all = append(all, httpwiretest.Case{Row: "settings.confirm", Request: confirm})
	put("general", settingsapi.GeneralSettings{TimeZone: "Europe/Paris"})
	put("keeping", store.Keeping{MessageDays: 1, EveryoneDays: 1, WorkDays: 1, RecordDays: httpwire.Null[store.RecordDays]{V: 30, Valid: true}, VersionDays: 1, NameHours: 2, NameWaits: 1})
	put("store", store.Size{MaxMB: httpwire.Null[store.MB]{V: 1000, Valid: true}})
	put("backups", backupapi.Settings{Hour: 4, Nightly: 8, ByHand: 7, ByKey: 3})
	put("paths", store.Paths{Root: "/git"})
	put("log", store.Log{Level: "debug"})
	return append(all, httpwiretest.Case{Row: "settings.sections", Request: l.request("ann", "GET", "/api/settings/sections", nil)},
		httpwiretest.Case{Row: "settings.changes", Request: l.request("ann", "GET", "/api/settings/changes", nil)},
		httpwiretest.Case{Row: "settings.export", Request: l.request("ann", "GET", "/api/settings/export", nil)},
		httpwiretest.Case{Row: "settings.import", Request: l.request("ann", "POST", "/api/settings/import", json.RawMessage(`{"app":"another"}`))},
		httpwiretest.Case{Row: "settings.import.check", Request: l.request("ann", "POST", "/api/settings/import/check", json.RawMessage(`{"app":"another"}`))})
}

// "A key as well as a person, but not what deletes": refused at that field alone, in a save and in a file.
func TestSettings_whoMaySave(t *testing.T) {
	l := newSettingsLab(t)
	defer l.end()
	l.register("ann")
	k := section[store.Keeping](l, "keeping").Value
	k.MessageDays, k.WorkDays, k.RecordDays.V = 2, 20, 30
	if got := at(t, saves(l, "ann", "keeping", k)); !slices.Equal(got, []string{"value.message_days person_required", "value.record_days person_required"}) {
		t.Errorf("a key shortens two: %v", got)
	}
	if now := section[store.Keeping](l, "keeping"); now.Saved != nil {
		t.Errorf("it was saved: %+v", now)
	}
	k.MessageDays, k.RecordDays = 5, httpwire.Null[store.RecordDays]{}
	if w := saves(l, "ann", "keeping", k); w.Code != http.StatusOK {
		t.Errorf("a key makes them longer: %d %s", w.Code, w.Body)
	}
	k.RecordDays = httpwire.Null[store.RecordDays]{V: 3650, Valid: true}
	if got := at(t, saves(l, "ann", "keeping", k)); !slices.Equal(got, []string{"value.record_days person_required"}) {
		t.Errorf("a key ends what was for ever: %v", got)
	}
	if w := l.longAgo(saveOf(l, "user", "keeping", section[store.Keeping](l, "keeping").Tag, k)); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "auth_recent_auth_required") {
		t.Errorf("a person who has signed in an hour ago: %d %s", w.Code, w.Body)
	}
	if w := saves(l, "user", "keeping", k); w.Code != http.StatusOK {
		t.Errorf("a person does: %d %s", w.Code, w.Body)
	}
	b := section[backupapi.Settings](l, "backups").Value
	b.Hour, b.Nightly, b.ByHand, b.ByKey = 4, 14, 7, 9
	if w := saves(l, "ann", "backups", b); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "person_required") {
		t.Errorf("a key sets the backups: %d %s", w.Code, w.Body)
	}
	if w := l.longAgo(saveOf(l, "user", "backups", section[backupapi.Settings](l, "backups").Tag, b)); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "full_sign_in") {
		t.Errorf("a person who has signed in an hour ago sets the backups: %d %s", w.Code, w.Body)
	}
	for who, w := range map[string]*httptest.ResponseRecorder{
		"a person sets the backups": saves(l, "user", "backups", b), "a key sets the size": saves(l, "ann", "store", store.Size{MaxMB: httpwire.Null[store.MB]{V: 100, Valid: true}}), "a key sets the paths": saves(l, "ann", "paths", store.Paths{Root: "/git"}),
	} {
		if w.Code != http.StatusOK {
			t.Errorf("%s: %d %s", who, w.Code, w.Body)
		}
	}
	file := func(who, change, to string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		l.Handler().ServeHTTP(w, l.request("ann", "GET", "/api/settings/export", nil))
		text := strings.Replace(w.Body.String(), change, to, 1)
		if text == w.Body.String() {
			t.Fatalf("%s is not in %s", change, text)
		}
		w = httptest.NewRecorder()
		l.Handler().ServeHTTP(w, l.request(who, "POST", "/api/settings/import", json.RawMessage(text)))
		return w
	}
	if got := at(t, file("ann", `"message_days": 5`, `"message_days": 1`)); !slices.Equal(got, []string{"keeping.message_days person_required"}) {
		t.Errorf("a file that a key brings: %v", got)
	}
	if w := file("ann", `"nightly": 14`, `"nightly": 1`); w.Code != http.StatusOK || section[backupapi.Settings](l, "backups").Value != b {
		t.Errorf("a file changes the backups: %d %s", w.Code, w.Body)
	}
	if w := file("user", `"message_days": 5`, `"message_days": 1`); w.Code != http.StatusOK || section[store.Keeping](l, "keeping").Value.MessageDays != 1 {
		t.Errorf("a file that a person brings: %d %s", w.Code, w.Body)
	}
	w := httptest.NewRecorder()
	l.Handler().ServeHTTP(w, l.request("ann", "GET", "/api/settings/changes", nil))
	for _, who := range []string{`"@ann on one"`, `"user"`} {
		if !strings.Contains(w.Body.String(), who) {
			t.Errorf("the history does not name %s: %s", who, w.Body)
		}
	}
}

// Messages of two days, and their time goes from three days to one: the check says how many, each has a day more, and then it ends.
func TestSettings_shorter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLabIn(t, t.TempDir(), false, slow)
		defer l.end()
		time.Sleep(time.Millisecond)
		l.register("ann", "eve")
		post := func() wire.Number {
			return say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "t"}).Item.ID
		}
		old := []wire.Number{post(), post()}
		time.Sleep(48 * time.Hour)
		l.register("ann")
		young := post()
		k := section[store.Keeping](l, "keeping").Value
		k.MessageDays = 1
		check := say[httpwire.Checked](l, "user", "POST", "/api/settings/keeping/check", sent[store.Keeping]{k})
		if b, _ := json.Marshal(check); !strings.Contains(string(b), `"code":"save_deletes"`) || !strings.Contains(string(b), `"count":3`) || !strings.Contains(string(b), `"oldest_at"`) {
			t.Errorf("the check says %s", b)
		}
		if w := saves(l, "user", "keeping", k); w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		there := func(id wire.Number) bool {
			w := httptest.NewRecorder()
			l.Handler().ServeHTTP(w, l.request("ann", "GET", fmt.Sprintf("/api/items/%d", id), nil))
			return w.Code == http.StatusOK
		}
		time.Sleep(23 * time.Hour)
		if !there(old[0]) || !there(old[1]) || !there(young) {
			t.Error("within the day more one of them is gone")
		}
		time.Sleep(time.Hour + 2*slow)
		if there(old[0]) || there(old[1]) || there(young) {
			t.Error("after the day more one of them is there")
		}
	})
}

// Two people have the same section open, and one answer is lost on its way.
// Each number has its least and its most, two of them null as well, and the log its four levels.
func TestSettings_limits(t *testing.T) {
	l := newSettingsLab(t)
	defer l.end()
	takes := func(name, field string, v any) bool {
		now := section[map[string]any](l, name)
		now.Value[field] = v
		w := save(l, "user", name, now.Tag, now.Value)
		if w.Code == http.StatusOK {
			return true
		}
		if got := at(t, w); len(got) != 1 || !strings.HasPrefix(got[0], "value."+field+" ") {
			t.Errorf("%s with %v is refused with %v", field, v, got)
		}
		return false
	}
	for field, b := range map[string]struct {
		section     string
		least, most int
		none        bool
	}{
		"message_days": {"keeping", 1, 365, false}, "everyone_days": {"keeping", 1, 365, false}, "work_days": {"keeping", 1, 365, false}, "record_days": {"keeping", 30, 3650, true},
		"version_days": {"keeping", 1, 365, false}, "name_hours": {"keeping", 2, 720, false}, "name_waits_days": {"keeping", 1, 30, false}, "max_mb": {"store", 100, 1_000_000, true},
	} {
		for v, want := range map[any]bool{-1: false, 0: false, b.least - 1: false, b.least: true, b.most: true, b.most + 1: false, nil: b.none} {
			if got := takes(b.section, field, v); got != want {
				t.Errorf("%s with %v is taken: %t", field, v, got)
			}
		}
	}
	for level, want := range map[string]bool{"debug": true, "info": true, "warn": true, "error": true, "trace": false, "": false} {
		if got := takes("log", "level", level); got != want {
			t.Errorf("the level %q is taken: %t", level, got)
		}
	}
}

func TestSettings_twoAtOnce(t *testing.T) {
	l := newSettingsLab(t)
	defer l.end()
	v := section[store.Log](l, "log")
	first := save(l, "user", "log", v.Tag, store.Log{Level: "debug"})
	again := save(l, "user", "log", v.Tag, store.Log{Level: "debug"})
	other := save(l, "ann", "log", v.Tag, store.Log{Level: "error"})
	if first.Code != http.StatusOK || again.Code != http.StatusOK || other.Code != http.StatusPreconditionFailed {
		t.Errorf("the first %d, sent again %d, the other %d", first.Code, again.Code, other.Code)
	}
	if got := section[store.Log](l, "log").Value.Level; got != "debug" {
		t.Errorf("the level is %q", got)
	}
}

// A file of settings goes out, and into an empty grelot.
func TestSettings_file(t *testing.T) {
	from, into := newSettingsLab(t), newSettingsLab(t)
	defer from.end()
	defer into.end()
	k := section[store.Keeping](from, "keeping").Value
	k.MessageDays, k.RecordDays = 9, httpwire.Null[store.RecordDays]{}
	for _, w := range []*httptest.ResponseRecorder{
		saves(from, "user", "keeping", k), saves(from, "user", "general", settingsapi.GeneralSettings{TimeZone: "Asia/Tokyo"}), saves(from, "user", "paths", store.Paths{Root: "/git"}), saves(from, "user", "log", store.Log{Level: "debug"}),
	} {
		if w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	w := httptest.NewRecorder()
	from.Handler().ServeHTTP(w, from.request("user", "GET", "/api/settings/export", nil))
	file, _ := io.ReadAll(w.Body)
	w = httptest.NewRecorder()
	into.Handler().ServeHTTP(w, into.request("user", "POST", "/api/settings/import", json.RawMessage(file)))
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := section[store.Keeping](into, "keeping").Value; got != k {
		t.Errorf("it keeps %+v, want %+v", got, k)
	}
	if set := into.set.Load(); set.Zone.String() != "Asia/Tokyo" || set.Root != "/git" || set.Level != "info" {
		t.Errorf("the server goes by %+v", set)
	}
	if w.Header().Get(wire.HeaderPaths) == "" {
		t.Error("no answer says where the repositories lie")
	}
}

func TestSettings_pathsStored(t *testing.T) {
	l := newSettingsLab(t)
	defer l.end()
	l.register("ann")
	say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{Path: "/workspace/x", Title: "t"})
	if got := at(t, saves(l, "user", "paths", store.Paths{Root: "/git"})); !slices.Equal(got, []string{"value.root paths_stored"}) {
		t.Errorf("refused: %v", got)
	}
	check := say[httpwire.Checked](l, "user", "POST", "/api/settings/paths/check", sent[store.Paths]{store.Paths{Root: "/git"}})
	if b, _ := json.Marshal(check); !strings.Contains(string(b), `"code":"paths_stored","count":1`) {
		t.Errorf("the check says %s", b)
	}
	if w := saves(l, "user", "paths", store.Paths{Root: "/workspace"}); w.Code != http.StatusOK {
		t.Errorf("the same path again: %d", w.Code)
	}
}

// The hour of the backup is one of the user's time zone.
func TestSettings_hourOfTheBackup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLabIn(t, t.TempDir(), true, slow)
		defer l.end()
		time.Sleep(2 * beat)
		for _, w := range []*httptest.ResponseRecorder{saves(l, "user", "general", settingsapi.GeneralSettings{TimeZone: "Asia/Tokyo"}), saves(l, "user", "backups", backupapi.Settings{Hour: 5, Nightly: 7, ByHand: 7, ByKey: 3})} {
			if w.Code != http.StatusOK {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		}
		synctest.Wait()
		l.log.Reset()
		time.Sleep(time.Until(time.Date(2000, 1, 1, 21, 0, 0, 0, time.UTC))) // six in Tokyo
		synctest.Wait()
		var made []time.Time
		for line := range strings.Lines(l.log.String()) {
			var said struct {
				Time time.Time
				Msg  string
			}
			if err := json.Unmarshal([]byte(line), &said); err != nil {
				t.Fatal(err)
			}
			if said.Msg == "backup.made" {
				made = append(made, said.Time.UTC())
			}
		}
		if len(made) != 2 || made[0].Hour() != 20 || made[1].Hour() != 20 || made[1].Minute() > 1 { // of each file
			t.Errorf("made at %v, want one of each file at 20:00 in UTC", made)
		}
	})
}

// Whoever moves the hour and the zone on and on pushes no older night out: one date has one backup.
func TestSettings_movesTheNight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		l := newLabIn(t, dir, true, slow)
		defer l.end()
		time.Sleep(2 * beat)
		dates := func() (all []string) {
			files, err := filepath.Glob(filepath.Join(dir, "backups", "grelot-2*.db"))
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range files {
				all = append(all, strings.TrimPrefix(filepath.Base(f), "grelot-")[:8])
			}
			return all
		}
		write := func() {
			l.register("ann")
			say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "t"})
		}
		b := backupapi.Settings{Hour: 2, Nightly: 2, ByHand: 7, ByKey: 3} // two, so that a few days are enough
		if err := l.store.DB().Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := l.store.Settings().Backups.Change(ctx, tx, "user", func(v *backupapi.Settings) error { *v = b; return nil })
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := l.takeOver(t.Context()); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			write()
			time.Sleep(24 * time.Hour)
		}
		before := dates()
		zones := []settingsapi.TimeZone{"Asia/Kolkata", "Europe/Paris", "UTC"}
		l.log.Reset()
		for n := range 12 {
			write()
			b.Hour = backupapi.Hour((time.Now().UTC().Hour() + 2) % 24)
			for _, w := range []*httptest.ResponseRecorder{saves(l, "user", "backups", b), saves(l, "ann", "general", settingsapi.GeneralSettings{TimeZone: zones[n%3]})} {
				if w.Code != http.StatusOK {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
			}
			time.Sleep(time.Hour)
		}
		synctest.Wait()
		after := dates()
		if made := len(l.told("backup.made")); made < 4 {
			t.Fatalf("%d backups were made, so nothing was asked", made)
		}
		if one := slices.Compact(slices.Clone(after)); len(before) != 2 || len(after) != 2 || len(one) != 2 || after[0] != before[1] {
			t.Errorf("there were the nights %v, and after half a day %v", before, after)
		}
	})
}

// "Refused from 90 for everything that adds; reading, deleting, finishing and the user's own answers always work."
func TestStore_nearlyFull(t *testing.T) {
	l := newSettingsLab(t)
	defer l.end()
	l.register("ann", "eve")
	path := func(id wire.Number, more string) string { return fmt.Sprintf("/api/items/%d%s", id, more) }
	post := func(n wire.NewItem) wire.Posted {
		n.Path, n.Title = "/workspace/x", "t"
		return say[wire.Posted](l, "ann", "POST", "/api/items", n)
	}
	message, work, doc := post(wire.NewItem{}).Item.ID, post(wire.NewItem{Task: true}).Item.ID, post(wire.NewItem{Document: true, Text: wire.Text(strings.Repeat("0123456789 abcdef\n", 60000))})
	stored(l, "create table ballast(b)")
	stored(l, "insert into ballast values(zeroblob(101 << 20))") // more than the least that one can set
	if w := saves(l, "ann", "store", store.Size{MaxMB: httpwire.Null[store.MB]{V: 100, Valid: true}}); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	refused := func(who, method, at string, body any, tag string) string {
		r := l.request(who, method, at, body)
		if tag != "" {
			r.Header.Set("If-Match", `"`+tag+`"`)
		}
		w := httptest.NewRecorder()
		l.Handler().ServeHTTP(w, r)
		if w.Code < 300 {
			return ""
		}
		e, _ := httpwire.DecodeEnvelope(w.Body.Bytes())
		return string(e.Code)
	}
	const no = condFull
	for _, c := range []struct {
		who, method, at string
		body            any
		tag, want       string
	}{
		{"ann", "POST", "/api/items", wire.NewItem{Path: "/workspace/x", Title: "t"}, "", no},
		{"ann", "POST", "/api/items", wire.NewItem{Answers: message, Text: "t"}, "", no},
		{"ann", "PUT", path(doc.Item.ID, ""), wire.ChangeItem{Text: new(wire.Text("other words"))}, doc.Tag, no},
		{"ann", "PUT", path(doc.Item.ID, ""), wire.ChangeItem{Path: "/workspace/y"}, doc.Tag, ""},
		{"new", "POST", "/api/register", wire.Register{Name: "joe", Description: "x"}, "", ""},
		{"ann", "GET", "/api/me", nil, "", ""},
		{"ann", "POST", "/api/me/change", wire.ChangeMe{Description: "y"}, "", ""},
		{"ann", "GET", "/api/agents", nil, "", ""},
		{"ann", "GET", "/api/items?at=/workspace", nil, "", ""},
		{"ann", "GET", path(message, ""), nil, "", ""},
		{"ann", "GET", path(doc.Item.ID, "/versions"), nil, "", ""},
		{"eve", "POST", path(work, "/take"), nil, "", ""},
		{"eve", "POST", path(work, "/give"), wire.GiveItem{To: "ann"}, "", ""},
		{"ann", "POST", path(work, "/done"), wire.DoneItem{Result: "it works"}, "", ""},
		{"user", "POST", "/api/items", wire.NewItem{Answers: message, Text: "the user says so"}, "", ""},
		{"eve", "GET", "/api/inbox", nil, "", ""},
		{"ann", "POST", "/api/follows/add", wire.Spot{Item: message}, "", ""},
		{"ann", "DELETE", fmt.Sprintf("/api/follows?item=%d", message), nil, "", ""},
		{"eve", "POST", "/api/events/hold", wire.EndOfTurn{}, "", ""},
		{"eve", "POST", "/api/lifecycle/report", wire.Report{Event: wire.TurnEnded}, "", ""},
		{"eve", "POST", "/api/events/wait", wire.Wait{WaitMS: 1}, "", ""},
		{"ann", "GET", "/api/settings/store", nil, "", ""},
		{"ann", "POST", path(message, "/drop"), wire.DropItem{}, "", ""},
		{"eve", "POST", "/api/me/leave", nil, "", ""},
	} {
		if got := refused(c.who, c.method, c.at, c.body, c.tag); got != c.want {
			t.Errorf("%s of %s: %q, want %q", c.method, c.at, got, c.want)
		}
	}
	if n := strings.Count(l.log.String(), `"msg":"calls.call.refused","call":"items.create","code":"store_takes_nothing_new","agent":"ann","machine":"one"`); n != 2 {
		t.Errorf("the log has %d of two posts that were refused", n)
	}
	for range 20 { // more than any hole in the file
		if got := refused("user", "POST", "/api/items", wire.NewItem{Answers: doc.Item.ID, Text: wire.Text(strings.Repeat("0123456789 abcdef\n", 3000))}, ""); got != "" {
			t.Errorf("the user cannot answer any more: %s", got)
			break
		}
	}
	if err := errors.Join(l.store.Beat(t.Context()), l.store.Due(t.Context())); err != nil {
		t.Errorf("the minutes do not go on: %v", err)
	}
	if w := saves(l, "ann", "store", store.Size{MaxMB: httpwire.Null[store.MB]{V: 1000, Valid: true}}); w.Code != http.StatusOK {
		t.Errorf("nobody can raise it: %d %s", w.Code, w.Body)
	}
	if got := refused("ann", "POST", "/api/items", wire.NewItem{Path: "/workspace/x", Title: "t"}, ""); got != "" {
		t.Errorf("with a higher limit it still refuses: %s", got)
	}
	if w := saves(l, "ann", "store", store.Size{MaxMB: httpwire.Null[store.MB]{V: 100, Valid: true}}); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if err := l.notice(t.Context()); err != nil || !slices.Contains(l.told("condition.state.began"), "condition.state.began "+condFull) || !slices.Contains(l.told("condition.state.began"), "condition.state.began store_limit_reached") {
		t.Errorf("nobody hears that it takes nothing new: %v, %v", l.told("condition.state.began"), err)
	}
}

// What this version no longer takes counts as for ever, so whoever gives it a number again makes it shorter.
func TestSettings_keyAndANumberNoLongerTaken(t *testing.T) {
	dir := t.TempDir()
	l := newLabIn(t, dir, false)
	k := section[store.Keeping](l, "keeping").Value
	k.MessageDays, k.EveryoneDays = 9, 10
	if w := saves(l, "user", "keeping", k); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	stored(l, `update settings_sections set body = replace(replace(replace(body, '"record_days":365', '"record_days":3'), '"message_days":9', '"message_days":0'), '"everyone_days":10', '"everyone_days":"ten"') where name = 'keeping'`)
	l.end()
	l = newLabIn(t, dir, false) // a new version is a new start
	defer l.end()
	l.register("ann")
	k = section[store.Keeping](l, "keeping").Value // one of another type has its first value there
	k.MessageDays, k.RecordDays = 365, httpwire.Null[store.RecordDays]{V: 365, Valid: true}
	want := []string{"value.everyone_days person_required", "value.message_days person_required", "value.record_days person_required"}
	if got := at(t, saves(l, "ann", "keeping", k)); !slices.Equal(got, want) {
		t.Errorf("a key begins the deleting again: %v", got)
	}
	id := say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{Everyone: true, Title: "t"}).Item.ID
	if w := saves(l, "user", "keeping", k); w.Code != http.StatusOK {
		t.Errorf("a person puts it right: %d %s", w.Code, w.Body)
	}
	if w := l.confirms("ann"); w.Code != http.StatusForbidden {
		t.Errorf("a key says that the settings are right: %d %s", w.Code, w.Body)
	}
	if w := l.confirms("user"); w.Code >= 300 {
		t.Errorf("the person says that they are right: %d %s", w.Code, w.Body)
	}
	if ends := say[wire.Shown](l, "ann", "GET", fmt.Sprintf("/api/items/%d", id), nil).Item.EndsAt; ends == nil {
		t.Error("a message to everybody has no end after that")
	}
}

// Of a stored number that this version no longer takes nothing is deleted or refused, a condition says so, and no key gives the
// kept backups their number back.
func TestSettings_notTaken(t *testing.T) {
	l := newSettingsLab(t)
	defer l.end()
	l.register("ann")
	stored(l, `insert into settings_sections(name, body, at, who, tag, was, mark) values('backups', '{"hour":25,"nightly":"many","by_hand":-3,"by_key":4}', 1, 'user', 'x', '', ''), ('store', '{"max_mb":7}', 1, 'user', 'y', '', ''), ('general', '{"time_zone":"Mars/Base"}', 1, 'user', 'z', '', '')`)
	if err := errors.Join(l.takeOver(t.Context()), l.notice(t.Context())); err != nil {
		t.Fatal(err)
	}
	set := l.set.Load()
	if set.MaxMB != 0 || set.Zone != time.Local {
		t.Errorf("it goes by %+v", set)
	}
	if got := l.told("condition.state.began"); !slices.Equal(got, slices.Repeat([]string{"condition.state.began settings_invalid"}, 3)) {
		t.Errorf("it says %v", got)
	}
	b := section[backupapi.Settings](l, "backups").Value
	b.Hour, b.Nightly, b.ByHand = 2, 7, 7
	if w := saves(l, "ann", "backups", b); w.Code != http.StatusForbidden {
		t.Errorf("a key has the older backups removed: %d %s", w.Code, w.Body)
	}
	stored(l, `delete from settings_sections`)
	if err := errors.Join(l.takeOver(t.Context()), l.notice(t.Context())); err != nil || !slices.Equal(l.told("condition.state.ended"), slices.Repeat([]string{"condition.state.ended settings_invalid"}, 3)) {
		t.Errorf("once all is right again: %v, %v", l.told("condition.state.ended"), err)
	}
}

// confirms says that the settings are right as they are.
func (l *lab) confirms(who string) *httptest.ResponseRecorder {
	l.t.Helper()
	r := l.request(who, "POST", "/api/settings/confirm", nil)
	r.Header.Set("If-Match", `"`+say[settingsapi.Sections](l, "user", "GET", "/api/settings/sections", nil).Tag+`"`)
	w := httptest.NewRecorder()
	l.Handler().ServeHTTP(w, r)
	return w
}

func stored(l *lab, query string) {
	l.t.Helper()
	if err := l.store.DB().Save(l.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, query)
		return err
	}); err != nil {
		l.t.Fatal(err)
	}
}

// A level that this version does not know any more is no reason not to start.
func TestSettings_levelNoLongerKnown(t *testing.T) {
	l := newSettingsLab(t)
	defer l.end()
	l.logLevel = new(slog.LevelVar)
	if w := saves(l, "user", "log", store.Log{Level: "error"}); w.Code != http.StatusOK || l.logLevel.Level() != slog.LevelError {
		t.Fatalf("%d, and it logs %v", w.Code, l.logLevel.Level())
	}
	for _, level := range []string{"loud", "warn+4"} { // the log package would take the second one
		l.log.Reset()
		stored(l, `update settings_sections set body = '{"level":"`+level+`"}' where name = 'log'`)
		if err := l.takeOver(t.Context()); err != nil || l.logLevel.Level() != slog.LevelInfo || !strings.Contains(l.log.String(), `"settings.value.refused","setting":"log.level"`) {
			t.Errorf("with %s: %v, and it logs %v", level, err, l.logLevel.Level())
		}
	}
}
