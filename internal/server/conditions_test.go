//go:build linux

package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/health/v2/healthtest"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/go/storewire/backupapi"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// told are the lines of the log with one of these messages, each as its message and its code.
func (l *lab) told(which ...string) (all []string) {
	l.t.Helper()
	for line := range strings.Lines(l.log.String()) {
		var said struct{ Msg, Code, Detail, Name string }
		if err := json.Unmarshal([]byte(line), &said); err != nil {
			l.t.Fatal(err)
		}
		if slices.Contains(which, said.Msg) {
			all = append(all, strings.TrimSpace(said.Msg+" "+said.Code))
			if said.Msg == "condition.state.began" && said.Detail == "" {
				l.t.Errorf("%s: it does not say what helps", said.Code)
			}
		}
	}
	return all
}

// Every condition has a sentence that helps, and the list of them is one that a page can go by.
func TestConditions_help(t *testing.T) {
	if err := codes.Validate(); err != nil {
		t.Error(err)
	}
	healthtest.CheckDetail(t, codes, detail)
	for code := range helps {
		if !slices.Contains(codes.Names(), code) {
			t.Errorf("%s is no condition", code)
		}
	}
}

// "The log says each once when it begins and once when it ends": the folder of the backups is gone for two nights.
func TestConditions_backups(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		l := newLabIn(t, dir, true, slow)
		defer l.end()
		time.Sleep(2 * beat)
		synctest.Wait()
		if got := l.told("backup.made", "condition.state.began"); !slices.Equal(got, []string{"backup.made", "backup.made"}) {
			t.Fatalf("the first start has said %v, want a backup of each file", got)
		}
		l.log.Reset()
		l.register("ann", "eve")
		p := say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "a key"})
		say[wire.Posted](l, "ann", "POST", fmt.Sprintf("/api/items/%d/drop", p.Item.ID), wire.DropItem{})
		backups := filepath.Join(dir, "backups")
		if err := errors.Join(os.Rename(backups, backups+"-away"), os.WriteFile(backups, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
		night := rule.Night(time.Now().UTC())
		time.Sleep(time.Until(night) + 25*time.Hour)
		synctest.Wait()
		if got, want := l.told("condition.state.began", "condition.state.ended", "store.rewrite.done"), []string{"condition.state.began backup_failed", "store.rewrite.done", "condition.state.began backup_late"}; !slices.Equal(got, want) {
			t.Errorf("without the folder it says\n%v, want\n%v", got, want)
		}
		if code, says := l.health(); code != http.StatusServiceUnavailable || !strings.Contains(says, "backup_failed: The last backup has failed") {
			t.Errorf("without a backup its health is %d %s", code, says)
		}
		l.log.Reset()
		if err := errors.Join(os.Remove(backups), os.Rename(backups+"-away", backups)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Hour)
		synctest.Wait()
		got := l.told("backup.made", "condition.state.began", "condition.state.ended")
		slices.Sort(got)
		if want := []string{"backup.made", "backup.made", "condition.state.ended backup_failed", "condition.state.ended backup_late"}; !slices.Equal(got, want) {
			t.Errorf("with the folder again it says %v, want %v", got, want)
		}
		if code, says := l.health(); code != http.StatusOK {
			t.Errorf("with a good backup its health is %d %s", code, says)
		}
	})
}

// "A nightly job has failed: again after 15 minutes": the words that were taken back leave the file then, and not a night later.
func TestNights_again(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLab(t)
		defer l.end()
		time.Sleep(time.Millisecond)
		l.register("ann")
		p := say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "a key"})
		say[wire.Posted](l, "ann", "POST", fmt.Sprintf("/api/items/%d/drop", p.Item.ID), wire.DropItem{})
		time.Sleep(time.Until(rule.Night(time.Now())) - time.Second)
		undo := storetest.RefuseSaves(t, l.store.DB(), sqlitestore.ErrFull)
		time.Sleep(time.Minute)
		undo()
		time.Sleep(again - 2*time.Minute)
		synctest.Wait()
		if got := l.told("store.rewrite.done"); len(got) != 0 {
			t.Fatalf("the disk took nothing, and it says %v", got)
		}
		time.Sleep(3 * time.Minute)
		synctest.Wait()
		if got := l.told("store.rewrite.done"); len(got) != 1 {
			t.Errorf("a quarter of an hour later it says %v", got)
		}
	})
}

// "Nothing ends" while the accounts cannot be read: an older version that the next night would delete stays until they can be.
func TestNights_accountsLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLabIn(t, t.TempDir(), false, slow)
		defer l.end()
		time.Sleep(12 * time.Hour)
		l.register("ann")
		p := say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "a document", Document: true, Text: "one"})
		for _, text := range []wire.Text{"two", "three"} {
			r := l.request("ann", "PUT", fmt.Sprintf("/api/items/%d", p.Item.ID), wire.ChangeItem{Text: &text})
			r.Header.Set("If-Match", `"`+p.Tag+`"`)
			w := httptest.NewRecorder()
			if l.Handler().ServeHTTP(w, r); w.Code != http.StatusOK {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
				t.Fatal(err)
			}
		}
		after := func(long time.Duration, want int) {
			t.Helper()
			time.Sleep(long)
			synctest.Wait()
			var got int
			err := l.store.DB().Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
				got, _, err = sqlitestore.One(ctx, tx, func(r *sql.Rows) (n int, err error) { err = r.Scan(&n); return n, err }, "select count(*) from versions")
				return err
			})
			if err != nil || got != want {
				t.Errorf("there are %d older versions, %v, want %d", got, err, want)
			}
		}
		after(25*time.Hour, 2) // from now on a night keeps the last one of their day alone
		accounts, err := l.on.files.DB(people.FileName)
		if err != nil {
			t.Fatal(err)
		}
		undo := storetest.FailReads(t, accounts, errors.New("the disk is gone"))
		after(24*time.Hour, 2)
		undo()
		after(24*time.Hour, 1)
	})
}

// A share that has gone silent in the middle of a backup holds up the night's work, and nothing else.
func TestNights_silentBackup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLab(t)
		defer l.end()
		time.Sleep(time.Millisecond)
		l.register("ann", "eve")
		silent, over := make(chan struct{}), make(chan error, 1)
		go func() {
			over <- l.store.DB().BackupWith(context.Background(), filepath.Join(t.TempDir(), "silent.db"), func(context.Context, string, sqlitestore.Queryer) (string, error) {
				<-silent
				return "", errors.New("it was silent")
			})
		}()
		synctest.Wait()
		p := say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "a key"})
		say[wire.Posted](l, "ann", "POST", fmt.Sprintf("/api/items/%d/drop", p.Item.ID), wire.DropItem{})
		time.Sleep(time.Until(rule.Night(time.Now().UTC())) + 5*beat)
		short := say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "short", KeepMS: 60_000}).Item.ID
		time.Sleep(3 * beat)
		synctest.Wait()
		w := httptest.NewRecorder()
		l.Handler().ServeHTTP(w, l.request("ann", "GET", fmt.Sprintf("/api/items/%d", short), nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("a message does not end any more: %d", w.Code)
		}
		w = httptest.NewRecorder()
		l.Healthz().ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/healthz", nil))
		if w.Code != http.StatusOK || strings.Contains(l.log.String(), "clock.gap.moved") {
			t.Errorf("its health is %d, and the clock stood still: %t", w.Code, strings.Contains(l.log.String(), "clock.gap.moved"))
		}
		if got := l.told("store.rewrite.done"); len(got) != 0 {
			t.Errorf("the backup runs, and it says %v", got)
		}
		close(silent)
		<-over
		synctest.Wait()
		if got := l.told("store.rewrite.done"); len(got) != 1 {
			t.Errorf("the backup is over, and it says %v", got)
		}
	})
}

// A disk that takes nothing and gives nothing is said as far as anybody can ask.
func TestConditions_diskGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLab(t)
		defer l.end()
		time.Sleep(2 * beat)
		synctest.Wait()
		saves := storetest.RefuseSaves(t, l.store.DB(), sqlitestore.ErrFull)
		reads := storetest.FailReads(t, l.store.DB(), errors.New("the disk is gone"))
		time.Sleep(5 * beat)
		synctest.Wait()
		if got, want := l.told("condition.state.began", "condition.state.ended"), []string{"condition.state.began clock_failing", "condition.state.began store_saves_failing"}; !slices.Equal(slices.Sorted(slices.Values(got)), want) {
			t.Errorf("it says %v, want %v", got, want)
		}
		saves()
		reads()
		l.log.Reset()
		time.Sleep(3 * beat)
		synctest.Wait()
		if got, want := l.told("condition.state.began", "condition.state.ended"), []string{"condition.state.ended clock_failing", "condition.state.ended store_saves_failing"}; !slices.Equal(slices.Sorted(slices.Values(got)), want) {
			t.Errorf("with the disk again it says %v, want %v", got, want)
		}
	})
}

// While the folder of the store is away no name and no message ends, and they get that time back.
func TestConditions_folderGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		l := newLabIn(t, dir, false, slow)
		defer l.end()
		l.register("ann")
		time.Sleep(2 * beat)
		synctest.Wait()
		live, away := filepath.Join(dir, "sqlite-live"), filepath.Join(dir, "away")
		if err := os.Rename(live, away); err != nil {
			t.Fatal(err)
		}
		l.log.Reset()
		for round, want := range []int{http.StatusOK, http.StatusServiceUnavailable} { // one alone is a blink
			time.Sleep(slow)
			synctest.Wait()
			if code, says := l.health(); code != want {
				t.Errorf("after round %d without its folder its health is %d %s", round+1, code, says)
			}
		}
		time.Sleep(30 * time.Hour) // a name ends after 24
		synctest.Wait()
		if said := l.told("condition.state.began", "agents.name.ended"); !slices.Contains(said, "condition.state.began store_gone") || slices.ContainsFunc(said, func(s string) bool { return strings.HasPrefix(s, "agents.name.ended") }) {
			t.Errorf("without its folder it says %v", said)
		}
		if code, says := l.health(); code != http.StatusServiceUnavailable {
			t.Errorf("without its folder its health is %d %s", code, says)
		}
		if err := os.Rename(away, live); err != nil {
			t.Fatal(err)
		}
		l.log.Reset()
		time.Sleep(3 * slow)
		synctest.Wait()
		if said := l.told("condition.state.ended", "agents.name.ended"); !slices.Contains(said, "condition.state.ended store_gone") || slices.ContainsFunc(said, func(s string) bool { return strings.HasPrefix(s, "agents.name.ended") }) {
			t.Errorf("with its folder again it says %v", said)
		}
		if code, says := l.health(); code != http.StatusOK {
			t.Errorf("with its folder again its health is %d %s", code, says)
		}
	})
}

// A wake that its watcher has goes on waiting for a reaction when the server was started again, and nobody gets a second one.
func TestWait_reactionOverAStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		l := newLabIn(t, dir, false)
		time.Sleep(time.Millisecond)
		l.register("ann", "eve")
		woken := l.watch()
		l.send()
		<-woken
		l.wait(false) // it says that it has the wake
		time.Sleep(20 * time.Minute)
		began, got := l.began, l.got.Load()
		l.end()
		time.Sleep(3 * time.Hour) // that the server is off counts for nobody
		l = newLabIn(t, dir, false)
		defer l.end()
		l.began = began
		l.got.Store(got)
		again := 0
		live := func(d time.Duration) {
			for until := time.Now().Add(d); time.Now().Before(until); {
				if l.wait(false).Wake != "" {
					again++
				}
			}
		}
		live(35 * time.Minute)
		if l.idle("eve") {
			t.Error("eve has five minutes left to react, and nothing can wake it")
		}
		live(10 * time.Minute)
		if !l.idle("eve") {
			t.Error("eve did not react for an hour, and nobody finds out")
		}
		if again != 0 {
			t.Errorf("eve was woken %d times more", again)
		}
	})
}

// A clock that was set back by a month makes nobody wait a month for the next night.
func TestNights_clockSetBack(t *testing.T) {
	began := time.Date(2026, 12, 30, 3, 0, 1, 0, time.UTC)
	for name, c := range map[string]struct {
		now  time.Time
		want time.Duration
	}{
		"an hour later":    {began.Add(time.Hour), 23*time.Hour - time.Second},
		"the next night":   {began.Add(24 * time.Hour), 0},
		"a month set back": {began.Add(-30 * 24 * time.Hour), 0},
	} {
		if got := untilNight(began, c.now, time.UTC); max(got, 0) != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// "While nobody has an account: conditions and nothing else": no name ends, and no backup is made or removed. Once somebody has one,
// the names have the time that they had.
func TestRun_nobodyHasAnAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := &output{}
		d := openData(t, store.Config{Dir: t.TempDir(), Version: "test", Logger: slog.New(slog.NewJSONHandler(log, nil))}, sealed.NewEphemeral())
		defer d.close()
		accounts, err := d.files.DB(people.FileName)
		if err != nil {
			t.Fatal(err)
		}
		enabled := func(is int) {
			t.Helper()
			if err := accounts.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
				_, err := tx.ExecContext(ctx, "update access_users set enabled = ?", is)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		machine, err := d.store.Machine(t.Context(), "7", "one", d.people.Keys)
		if err == nil {
			_, err = d.store.Register(t.Context(), store.Session{Machine: machine, Tool: "claude", ID: "ann"}, store.Details{Name: "ann", Description: "works"})
		}
		if err != nil {
			t.Fatal(err)
		}
		enabled(0)
		c := d.config()
		c.Sealer = sealed.NewEphemeral()
		s, err := New(c)
		if err != nil {
			t.Fatal(err)
		}
		s.beat = slow
		ctx, stop := context.WithCancel(t.Context())
		over := make(chan error, 1)
		go func() { over <- s.Run(ctx) }()
		has := func(event string) bool { return strings.Contains(log.String(), event) }
		time.Sleep(50 * time.Hour)
		if has("agents.name.ended") || has("backup.made") {
			t.Errorf("nobody has an account, and the log says\n%s", log.String())
		}
		w := httptest.NewRecorder()
		s.Healthz().ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/healthz", nil))
		if w.Code != http.StatusOK {
			t.Errorf("a server that waits for its first person answers %d %s", w.Code, w.Body)
		}
		enabled(1)
		time.Sleep(23 * time.Hour)
		if has("agents.name.ended") || !has("backup.made") {
			t.Errorf("a day less an hour after that the log says\n%s", log.String())
		}
		time.Sleep(2 * time.Hour)
		if !has("agents.name.ended") {
			t.Error("a day after that the name has not ended")
		}
		stop()
		if err := <-over; err != nil {
			t.Error(err)
		}
	})
}

// "Ask at each beat; on an error nothing ends": the accounts cannot be read any more while the server runs. The names have the time
// that they had once they can.
func TestRun_accountsLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLabIn(t, t.TempDir(), true, slow)
		defer l.end()
		l.register("ann")
		time.Sleep(2 * beat)
		synctest.Wait()
		accounts, err := l.on.files.DB(people.FileName)
		if err != nil {
			t.Fatal(err)
		}
		undo := storetest.FailReads(t, accounts, errors.New("the disk is gone"))
		l.log.Reset()
		time.Sleep(50 * time.Hour)
		synctest.Wait()
		if got := l.told("condition.state.began", "agents.name.ended", "backup.removed"); !slices.Contains(got, "condition.state.began accounts_not_open") || slices.ContainsFunc(got, func(s string) bool { return !strings.HasPrefix(s, "condition.state.began") }) {
			t.Errorf("without the accounts it says %v", got)
		}
		if code, says := l.health(); code != http.StatusServiceUnavailable || !strings.Contains(says, "account") {
			t.Errorf("its health is %d %s", code, says)
		}
		undo()
		l.log.Reset()
		time.Sleep(20 * time.Hour)
		synctest.Wait()
		if got := l.told("condition.state.ended", "agents.name.ended"); !slices.Contains(got, "condition.state.ended accounts_not_open") || slices.Contains(got, "agents.name.ended") {
			t.Errorf("with the accounts again it says %v", got)
		}
		if code, says := l.health(); code != http.StatusOK {
			t.Errorf("its health is %d %s", code, says)
		}
	})
}

// "All backups stay while nobody can sign in, and for a day after that", also over a start, and also while nobody can read who has an
// account. The store has its backup each night then.
func TestBackups_accountsUnreadable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		l := newLabIn(t, dir, true, slow)
		defer func() { l.end() }()
		time.Sleep(time.Second) // or it is no later than the yes to the settings of the start
		if w := saves(l, "user", "backups", backupapi.Settings{Hour: 2, Nightly: 1, ByHand: 7, ByKey: 3}); w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		stored(l, "update settingsapi_shorter set saved_at = 1, again_at = 1") // the day after such a save is long over
		if err := l.takeOver(t.Context()); err != nil {
			t.Fatal(err)
		}
		after := func(long time.Duration, want int) {
			t.Helper()
			time.Sleep(long)
			synctest.Wait()
			if made, err := filepath.Glob(filepath.Join(dir, "backups", "grelot-2*.db")); err != nil || len(made) != want {
				t.Errorf("there are %v, %v, want %d", made, err, want)
			}
		}
		after(48*time.Hour, 1)
		accounts, err := l.on.files.DB(people.FileName)
		if err != nil {
			t.Fatal(err)
		}
		undo := storetest.FailReads(t, accounts, errors.New("the disk is gone"))
		after(24*time.Hour, 2)
		undo()
		time.Sleep(time.Hour)
		l.end()
		l = newLabIn(t, dir, true, slow)
		after(23*time.Hour, 3)
		after(24*time.Hour, 1)
	})
}

// health is what the health check is answered.
func (l *lab) health() (int, string) {
	w := httptest.NewRecorder()
	l.Healthz().ServeHTTP(w, httptest.NewRequestWithContext(l.t.Context(), "GET", "/healthz", nil))
	return w.Code, w.Body.String()
}

// figure is a line of the metrics page, by how it begins.
func (l *lab) figure(name string) string {
	w := httptest.NewRecorder()
	l.Metrics().ServeHTTP(w, httptest.NewRequestWithContext(l.t.Context(), "GET", "/metrics", nil))
	for line := range strings.Lines(w.Body.String()) {
		if value, is := strings.CutPrefix(line, name+" "); is {
			return strings.TrimSpace(value)
		}
	}
	return "none"
}

// "Unhealthy when no round has ended without a fault for three beats, and the list says the same": the store saves all the while.
func TestHealth_roundsThatFail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLab(t)
		defer l.end()
		time.Sleep(beat / 2)
		synctest.Wait()
		undo := storetest.FailReads(t, l.store.DB(), errors.New("a page of it cannot be read"))
		wrong := func() bool {
			all, _ := l.Conditions(t.Context())
			return slices.ContainsFunc(all, func(c health.Condition) bool { return c.Code == condClock })
		}
		time.Sleep(2 * beat)
		synctest.Wait()
		if code, says := l.health(); code != http.StatusOK || wrong() {
			t.Errorf("after two such rounds its health is %d %s, and the list says it: %t", code, says, wrong())
		}
		time.Sleep(beat)
		synctest.Wait()
		if code, says := l.health(); code != http.StatusServiceUnavailable || !strings.Contains(says, "do not end") || !wrong() {
			t.Errorf("after three its health is %d %s, and the list says it: %t", code, says, wrong())
		}
		undo()
		time.Sleep(beat)
		synctest.Wait()
		if code, says := l.health(); code != http.StatusOK || wrong() {
			t.Errorf("after a good one its health is %d %s, and the list says it: %t", code, says, wrong())
		}
	})
}

// Beside a backup of lost data the store is empty, and it stays so to everybody until somebody has an account: whoever makes one begins
// with nothing.
func TestCondition_lost(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		l := newLabIn(t, t.TempDir(), true)
		defer l.end()
		time.Sleep(time.Second)
		synctest.Wait()
		if err := os.CopyFS(filepath.Join(dir, "backups"), os.DirFS(filepath.Join(l.on.c.Dir, "backups"))); err != nil {
			t.Fatal(err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		log := slog.New(slog.DiscardHandler)
		files, err := store.OpenFiles(t.Context(), store.Config{Dir: dir, Version: "test", Logger: log})
		if err != nil || !files.Lost() {
			t.Fatalf("the data is not gone: %v", err)
		}
		if err := files.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		l := newLabIn(t, dir, false) // somebody has an account
		defer l.end()
		time.Sleep(time.Second)
		synctest.Wait()
		if code, says := l.health(); l.on.files.Lost() || code != http.StatusOK {
			t.Errorf("with an account the data is gone: %t, and the health is %d %s", l.on.files.Lost(), code, says)
		}
	})
}

// A full disk makes it unhealthy from the second round on, and a good round ends that.
func TestHealth_fullDisk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLab(t)
		defer l.end()
		time.Sleep(beat / 2)
		undo := storetest.RefuseSaves(t, l.store.DB(), sqlitestore.ErrFull)
		for round, want := range []int{http.StatusOK, http.StatusServiceUnavailable, http.StatusOK, http.StatusOK} {
			if round == 2 {
				undo()
			}
			time.Sleep(beat)
			synctest.Wait()
			if code, says := l.health(); code != want {
				t.Errorf("after round %d its health is %d %s", round+1, code, says)
			}
		}
	})
}

// A folder for the backups that is merely away, such as on a machine that sleeps, is no fault yet. One that took no backup is.
func TestHealth_backupFolderAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLab(t)
		defer l.end()
		time.Sleep(time.Second)
		dir := filepath.Join(t.TempDir(), "nas")
		if err := errors.Join(os.Mkdir(dir, 0o700), l.backups.MoveTo(t.Context(), dir), os.RemoveAll(dir)); err != nil {
			t.Fatal(err)
		}
		if _, err := l.backups.List(t.Context()); err != nil && !errors.Is(err, backup.ErrFolderGone) {
			t.Fatal(err)
		}
		time.Sleep(beat)
		synctest.Wait()
		if code, says := l.health(); code != http.StatusOK {
			t.Errorf("its health is %d %s", code, says)
		}
		if _, err := l.backups.Run(t.Context(), backup.ByHand, ""); !errors.Is(err, backup.ErrFolderGone) {
			t.Fatalf("the run ends with %v", err)
		}
		time.Sleep(beat)
		synctest.Wait()
		if code, says := l.health(); code != http.StatusServiceUnavailable || !strings.Contains(says, "mount it again") {
			t.Errorf("when a backup could not be written there its health is %d %s", code, says)
		}
	})
}

// The first round hangs: the list, the health and the deadline that an alarm reads say so.
func TestHealth_firstRoundHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := &output{}
		d := openData(t, store.Config{Dir: t.TempDir(), Version: "test", Logger: slog.New(slog.NewJSONHandler(log, nil))}, sealed.NewEphemeral())
		defer d.close()
		c := d.config()
		c.Sealer = sealed.NewEphemeral()
		s, err := New(c)
		if err != nil {
			t.Fatal(err)
		}
		l := &lab{Server: s, on: d, t: t, log: log}
		goOn, held, over := make(chan struct{}), make(chan struct{}), make(chan error, 2)
		go func() {
			over <- d.store.DB().Save(t.Context(), func(context.Context, *sqlitestore.Tx) error { close(held); <-goOn; return nil })
		}()
		<-held
		ctx, stop := context.WithCancel(t.Context())
		go func() { over <- s.Run(ctx) }()
		began := time.Now()
		time.Sleep(4 * beat)
		if got, want := l.figure("grelot_clock_deadline_timestamp_seconds"), strconv.FormatInt(began.Add(2*beat).Unix(), 10); got != want {
			t.Errorf("the deadline is %s, want %v", got, want)
		}
		if got := l.figure(`grelot_condition{code="clock_failing",id=""}`); got != "1" {
			t.Errorf("the figure is %s", got)
		}
		if code, _ := l.health(); code != http.StatusServiceUnavailable {
			t.Errorf("its health is %d", code)
		}
		close(goOn)
		time.Sleep(beat)
		if code, says := l.health(); code != http.StatusOK {
			t.Errorf("after a round its health is %d %s", code, says)
		}
		stop()
		if err := errors.Join(<-over, <-over); err != nil {
			t.Error(err)
		}
	})
}

// "It keeps its last value": the size of the store is near its limit, and then nobody can tell how large it is.
func TestCondition_nobodyCanTell(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		l := newLabIn(t, dir, false)
		defer l.end()
		time.Sleep(time.Second)
		l.register("ann")
		l.store.Limit(4)
		near := `grelot_condition{code="store_limit_near",id="grelot"}`
		for i := 0; l.figure(near) != "1"; i++ {
			if i > 100 {
				t.Fatal("the store does not grow")
			}
			say[wire.Posted](l, userName, "POST", "/api/items", wire.NewItem{Path: "/x", Title: "a document", Document: true, Text: wire.Text(strings.Repeat("a", 60_000))})
		}
		live := filepath.Join(dir, "sqlite-live")
		if err := os.Rename(live, live+"-away"); err != nil {
			t.Fatal(err)
		}
		if got := say[Status](l, "ann", "GET", "/api/status", nil); !slices.ContainsFunc(got.Conditions.Conditions, func(c httpwire.Condition[ConditionCode]) bool { return c.Code == "store_limit_near" }) {
			t.Errorf("the status no longer says it: %+v", got.Conditions)
		} else if got.DiskFreeBytes != nil {
			t.Errorf("the status knows of %d bytes on a disk that is gone", *got.DiskFreeBytes)
		}
		if near, gone := l.figure(near), l.figure(`grelot_condition{code="store_gone",id="grelot"}`); near != "1" || gone != "1" {
			t.Errorf("without its folder the store is near its limit: %s, and gone: %s", near, gone)
		}
		if err := os.Rename(live+"-away", live); err != nil {
			t.Fatal(err)
		}
		l.store.Limit(0)
		if got := l.figure(near); got != "0" {
			t.Errorf("without a limit it is near it: %s", got)
		}
	})
}

// The folders are looked at beside the calls and the clock, which a disk that hangs would hold up, and the list has what the last look found.
func TestReach_lastLook(t *testing.T) {
	l := newLab(t)
	defer l.end()
	wide := func() bool {
		all, err := l.Conditions(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(all, func(c health.Condition) bool { return c.Code == condReach && c.ID == "data_dir:keys" })
	}
	l.private["data_dir:keys"] = t.TempDir()
	if err := os.Chmod(l.private["data_dir:keys"], 0o777); err != nil {
		t.Fatal(err)
	}
	if wide() {
		t.Error("the list looks at the folder itself")
	}
	if l.LookAtFolders(); !wide() {
		t.Error("the list does not have what the look found")
	}
}

// Also while the store is not open the log says what begins and what is over.
func TestConditions_logWithoutStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := &output{}
		d := openData(t, store.Config{Dir: t.TempDir(), Version: "test", Logger: slog.New(slog.NewJSONHandler(log, nil))}, sealed.NewEphemeral())
		defer d.close()
		var file atomic.Pointer[health.Condition]
		c := d.config()
		c.Store, c.Sealer, c.Key = nil, sealed.NewEphemeral(), file.Load
		s, err := New(c)
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		over := make(chan error, 1)
		go func() { over <- s.Run(ctx) }()
		time.Sleep(time.Second)
		file.Store(new(condition("key_file_gone")))
		time.Sleep(beat)
		if says := log.String(); !regexp.MustCompile(`condition.state.began.*key_file_gone`).MatchString(says) {
			t.Errorf("the log says\n%s", says)
		}
		file.Store(nil)
		time.Sleep(beat)
		if says := log.String(); !regexp.MustCompile(`condition.state.ended.*key_file_gone`).MatchString(says) {
			t.Errorf("the log says\n%s", says)
		}
		stop()
		if err := <-over; err != nil {
			t.Error(err)
		}
	})
}

// Without the right key file nobody signs in with an authenticator app, and the server says so in its health. A file that has gone while
// it runs takes nothing away yet.
func TestKeyFile_health(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLabIn(t, t.TempDir(), false, slow)
		defer l.end()
		time.Sleep(time.Second) // its first round
		if l.KeepsBackups() {
			t.Error("a server on which all is well keeps every backup")
		}
		for code, want := range map[string]int{"key_file_missing": 503, "key_file_foreign": 503, "key_file_older": 503, "key_file_unusable": 503, "key_file_gone": 200} {
			l.keyFile.Store(new(condition(code)))
			time.Sleep(slow) // the next round
			synctest.Wait()
			if got, says := l.health(); got != want {
				t.Errorf("with %s its health is %d %s, want %d", code, got, says, want)
			}
			if got := l.figure(`grelot_condition{code="` + code + `",id=""}`); got != "1" {
				t.Errorf("the figure for %s is %s", code, got)
			}
			if l.KeepsBackups() != (want == 503) {
				t.Errorf("with %s every backup stays: %t", code, l.KeepsBackups())
			}
			if l.keyFile.Store(nil); l.KeepsBackups() {
				t.Errorf("%s is over, and the server still says that nobody can sign in", code)
			}
		}
		l.unread.Store(true)
		if !l.KeepsBackups() {
			t.Error("nobody can read the accounts, and backups go")
		}
	})
}
