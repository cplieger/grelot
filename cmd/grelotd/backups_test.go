//go:build linux

package main_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/storewire/backupapi"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/people/peopletest"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// command runs the program on a folder while its server is stopped, and gives what it said.
func command(t testing.TB, dir string, args ...string) (code int, said string) {
	t.Helper()
	return ended(t, prepared(dir, plain(), args...))
}

func prepared(dir, name string, args ...string) *exec.Cmd {
	c := exec.Command(name, args...)
	c.Env = []string{atOnce, "DATA_DIR=" + dir}
	return c
}

func ended(t testing.TB, c *exec.Cmd) (code int, said string) {
	t.Helper()
	out, err := c.CombinedOutput()
	if exit, failed := errors.AsType[*exec.ExitError](err); failed {
		return exit.ExitCode(), string(out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, string(out)
}

// done runs a command that works.
func done(t testing.TB, dir string, args ...string) string {
	t.Helper()
	code, said := command(t, dir, args...)
	if code != 0 {
		t.Fatalf("grelotd %s ends with %d:\n%s", strings.Join(args, " "), code, said)
	}
	return said
}

var aName = regexp.MustCompile(`grelot-\d{8}T\d{6}Z\.db`)

// saved makes a backup and gives its name.
func saved(t testing.TB, dir string) string {
	t.Helper()
	said := done(t, dir, "store", "backup")
	name := aName.FindString(said)
	if name == "" {
		t.Fatalf("it names no backup:\n%s", said)
	}
	return name
}

// life is what two agents and the user have said and done, and where to read it again.
type life struct {
	ann, eve       agent
	reads          []string
	work, document wire.Number
	last           wire.Number
	tag            string
}

func (r *running) life() *life {
	r.t.Helper()
	l := &life{ann: r.register("ann", "/workspace/x"), eve: r.register("eve")}
	post := func(a agent, n wire.NewItem) wire.Number {
		p := a.post(n)
		l.last = p.Item.ID
		l.reads = append(l.reads, itemPath(p.Item.ID, ""))
		l.tag = p.Tag
		return p.Item.ID
	}
	l.work = post(l.ann, wire.NewItem{Path: "/workspace/x", Title: "work", Text: "the text of the work", Task: true})
	ask[wire.Posted](l.eve, "POST", itemPath(l.work, "/take"), struct{}{})
	l.document = post(l.eve, wire.NewItem{Path: "/workspace/x", Title: "document", Text: "version one", Document: true})
	ask[wire.Posted](l.eve, "PUT", itemPath(l.document, ""), wire.ChangeItem{Text: new(wire.Text("version two"))}, ifMatch(l.tag))
	post(l.ann, wire.NewItem{Path: "/workspace/x", Title: "a vote", Ask: wire.Names{"eve"}, Choices: wire.Choices{"yes", "no"}})
	post(l.ann, wire.NewItem{Path: "/workspace/x", Title: "for the user", Ask: wire.Names{"user"}})
	post(l.ann, wire.NewItem{To: wire.Names{"eve"}, Title: "to eve", Text: "to eve alone"})
	l.reads = append(l.reads, "/api/items?"+values("at", "/"), "/api/items?"+values("mine", "true"), "/api/agents", "/api/inbox", itemPath(l.document, "/versions"))
	return l
}

var anInstant = regexp.MustCompile(`"[0-9-]+T[0-9:.]+Z"|"mark":"[^"]*"|"(page|tag)":"[^"]*"`)

// says is what every read answers now, without the times: a deadline moves with the time that the server was off.
func (l *life) says(r *running) string {
	r.t.Helper()
	var all strings.Builder
	for _, a := range []*agent{&l.ann, &l.eve} {
		a.r = r
		for _, path := range l.reads {
			got, err := a.send(r.t.Context(), "GET", path, nil, header{httpwire.HeaderPassive, "?1"})
			if err != nil || got.status != http.StatusOK {
				r.t.Fatalf("%s: %d %s, %v", path, got.status, got.body, err)
			}
			fmt.Fprintf(&all, "%s %s: %d %s\n", a.session, path, got.status, anInstant.ReplaceAll(got.body, []byte("-")))
		}
	}
	return all.String()
}

// differs shows the first line in which two answers are not the same.
func differs(got, want string) string {
	is, was := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := range min(len(is), len(was)) {
		if is[i] != was[i] {
			n := 0
			for n < min(len(is[i]), len(was[i])) && is[i][n] == was[i][n] {
				n++
			}
			n = max(0, n-60)
			return fmt.Sprintf("%.60s says at %d\n%.300s\nwant\n%.300s", is[i], n, is[i][n:], was[i][n:])
		}
	}
	return "one of them says more"
}

// A store that is gone while backups are there, or that is damaged: the server says what helps and answers nobody, and the
// commands that it names bring everything back. "Nothing is ever replaced by itself."
func TestStore_lost(t *testing.T) {
	t.Parallel()
	r := start(t, "", plainly)
	l := r.life()
	r.stop()
	name := saved(t, r.dir)
	r = start(t, r.dir, plainly)
	want := l.says(r)
	in := l.eve.inbox()
	l.ann.post(wire.NewItem{Path: "/workspace/x", Title: "since the backup"})
	later := r.register("later")
	r.stop()
	live := filepath.Join(r.dir, "sqlite-live")
	for what, lose := range map[string]func(dir string) error{
		"its folder is gone": os.RemoveAll,
		"the file is gone, and its log is there": func(dir string) error {
			return errors.Join(os.Remove(filepath.Join(dir, "grelot.db")), os.WriteFile(filepath.Join(dir, "grelot.db-wal"), []byte("the newest data"), 0o600))
		},
		"the file is damaged": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "grelot.db"), []byte(strings.Repeat("no database", 1000)), 0o600)
		},
	} {
		t.Run(what, func(t *testing.T) {
			if err := lose(live); err != nil {
				t.Fatal(err)
			}
			r := start(t, r.dir, plainly)
			for _, words := range []string{"grelotd store backups", "grelotd store restore", "grelotd store reset grelot"} {
				until(t, "the log names "+words, func() bool { return strings.Contains(r.log.String(), words) }) // what is wrong is told once the ports are open
			}
			resp, err := http.Get(r.ops + "/healthz")
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Health-Failing") != "store_not_open" || !strings.Contains(string(b), "grelotd store backups") || !strings.Contains(string(b), "grelotd store restore") {
				t.Errorf("its health is %d of %q: %s", resp.StatusCode, resp.Header.Get("Health-Failing"), b)
			}
			if resp, err := http.Get(r.ops + "/metrics"); err != nil || resp.StatusCode != http.StatusOK {
				t.Errorf("/metrics: %v %v", resp, err)
			} else {
				_ = resp.Body.Close()
			}
			eve := r.on("one", "eve")
			eve.refused("store_not_open", "GET", "/api/me", nil)
			eve.refused("store_not_open", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "t"})
			unknown := "auth_key_invalid"
			if what == "its folder is gone" { // with the keys in it
				unknown = "store_not_open"
			}
			eve.refused(unknown, "GET", "/api/me", nil, header{"Authorization", "Bearer another"})
			r.stop()
			if _, err := os.Stat(filepath.Join(live, "grelot.db")); what != "the file is damaged" && err == nil {
				t.Error("it has made a store of its own")
			}
			if said := done(t, r.dir, "store", "backups"); !strings.Contains(said, name) {
				t.Errorf("the backup is not in the list:\n%s", said)
			}
			code, said := command(t, r.dir, "store", "restore", name)
			if code != 0 && strings.Contains(said, "--without-today=grelot") { // what only the lost file has is a question to a person
				code, said = command(t, r.dir, "store", "restore", name, "--without-today=grelot")
			}
			if code != 0 {
				if what == "the file is gone, and its log is there" && strings.Contains(said, "move the log to another folder") {
					if err := os.Rename(filepath.Join(live, "grelot.db-wal"), filepath.Join(t.TempDir(), "grelot.db-wal")); err != nil {
						t.Fatal(err)
					}
					done(t, r.dir, "store", "restore", name)
				} else {
					t.Fatalf("restore: %d %s", code, said)
				}
			}
			if what == "its folder is gone" {
				done(t, r.dir, "store", "reset", "accounts")
				seed(t, r.dir) // the person sets it up again, and gives the machines new keys with the same names
			}
			r = start(t, r.dir, plainly)
			if !strings.Contains(r.log.String(), `"msg":"store.restore.ended"`) || !strings.Contains(r.log.String(), name) {
				t.Errorf("the log does not say what came back:\n%s", r.log)
			}
			if got := l.says(r); got != want {
				t.Error(differs(got, want))
			}
			l.eve.refused("restored", "POST", "/api/inbox/read", wire.Read{Page: wire.Mark(in.Page)})
			later.r = r
			later.refused("not_registered", "GET", "/api/me", nil)
			later.register("later")
			r.stop()
			r = start(t, r.dir, plainly)
			if strings.Contains(r.log.String(), "store.restore.ended") {
				t.Errorf("the start after that says it again:\n%s", r.log)
			}
			r.stop()
			if back := done(t, r.dir, "store", "restore", name); !strings.Contains(back, "Taken back") {
				t.Error(back)
			}
		})
	}
}

// "The whole text stands only when nobody has confirmed the settings of the store that lies there now."
func TestRestore_saysWhatCounts(t *testing.T) {
	t.Parallel()
	r := start(t, "")
	r.register("ann")
	r.stop()
	name := saved(t, r.dir)
	for _, c := range []struct {
		does []string
		asks bool
	}{
		{[]string{"restore", strings.Replace(name, "grelot-", "grelot-accounts-", 1)}, false},
		{[]string{"restore", name}, true},
		{[]string{"back"}, true}, // what was new in the store of then can be old by now
	} {
		if said := done(t, r.dir, append([]string{"store"}, c.does...)...); strings.Contains(said, "Nothing ends and no backup is removed until you have confirmed") != c.asks || strings.Contains(said, "saved") {
			t.Errorf("%v says\n%s", c.does, said)
		}
	}
}

// A store that is lost before there was a backup of it is no first start: the server's own key says so.
func TestStore_lostWithoutABackup(t *testing.T) {
	t.Parallel()
	r := start(t, "")
	r.register("ann")
	r.stop()
	if err := errors.Join(os.RemoveAll(filepath.Join(r.dir, "sqlite-live")), os.RemoveAll(filepath.Join(r.dir, "backups"))); err != nil {
		t.Fatal(err)
	}
	r = start(t, r.dir)
	r.on("one", "ann").refused("store_not_open", "GET", "/api/me", nil)
	r.stop()
	done(t, r.dir, "store", "reset", "grelot")
	seed(t, r.dir)
	start(t, r.dir).register("ann")
}

// After a backup came back over a newer store no number is given twice.
func TestStore_numbers(t *testing.T) {
	t.Parallel()
	r := start(t, "", plainly)
	l := r.life()
	r.stop()
	name := saved(t, r.dir)
	r = start(t, r.dir, plainly)
	l.ann.r = r
	newer := l.ann.post(wire.NewItem{Path: "/workspace/x", Title: "since the backup"}).Item.ID
	r.stop()
	done(t, r.dir, "store", "restore", name)
	r = start(t, r.dir, plainly)
	l.ann.r = r
	l.ann.refused("no_item", "GET", itemPath(newer, ""), nil)
	if id := l.ann.post(wire.NewItem{Path: "/workspace/x", Title: "new"}).Item.ID; id <= newer {
		t.Errorf("%d is given a second time, after %d", id, newer)
	}
}

// Each command of `store help` does what it says, and another user changes nothing.
func TestStore_commands(t *testing.T) {
	t.Parallel()
	dir, prog := reachable(t)
	r := start(t, dir, plainly)
	r.life()
	if code, said := command(t, r.dir, "store", "check"); code != 1 || !strings.Contains(said, "is running. Stop it first.") {
		t.Errorf("beside a running server: %d %s", code, said)
	}
	r.stop()
	help := done(t, r.dir, "store", "help")
	if _, said := command(t, r.dir, "store", "nonsense"); !strings.Contains(help, "Stop grelot before") || !strings.Contains(said, "grelotd store help") {
		t.Errorf("the commands are not named as one types them:\n%s\n%s", help, said)
	}
	for _, c := range []struct{ name, args, says string }{
		{"check", "", "grelot: in order."},
		{"backup", "", "grelot-"},
		{"backups", "", "by_hand"},
		{"restore", "NAME", "Taken back."},
		{"back", "", "Done."},
		{"reset", "grelot", "new and empty"},
		{"confirm", "grelot", ""},
	} {
		if !strings.Contains(help, "grelotd store "+c.name) {
			t.Errorf("store help does not know %s:\n%s", c.name, help)
		}
		args := []string{"store", c.name}
		switch c.args {
		case "NAME":
			args = append(args, aName.FindString(done(t, r.dir, "store", "backups")))
		case "":
		default:
			args = append(args, c.args)
		}
		if os.Getuid() == 0 && c.name != "confirm" {
			before := folderOf(t, r.dir)
			stranger := prepared(r.dir, prog, args...)
			stranger.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65532, Gid: 65532}}
			if code, said := ended(t, stranger); code != 1 || said == "" {
				t.Errorf("another user, %v: %d %s", args, code, said)
			}
			if now := folderOf(t, r.dir); !slices.Equal(now, before) {
				t.Errorf("another user has changed something with %v: %v, before %v", args, now, before)
			}
		}
		if code, said := command(t, r.dir, args...); code != 0 || !strings.Contains(said, c.says) {
			t.Errorf("%v: %d %s", args, code, said)
		}
	}
	if code, said := command(t, r.dir, "store", "sing"); code != 2 || !strings.Contains(said, "there is no such command") {
		t.Errorf("store sing: %d %s", code, said)
	}
	for _, args := range [][]string{{"reset"}, {"reset", "all"}, {"reset", "messages", "now"}} {
		if code, said := command(t, r.dir, args...); code != 2 || !strings.Contains(said, "usage: ") {
			t.Errorf("%v: %d %s", args, code, said)
		}
	}
}

// reachable is a folder that every user can reach, and the program in it.
func reachable(t testing.TB) (dir, prog string) {
	t.Helper()
	top, err := os.MkdirTemp("/var/tmp", "grelotd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(top) })
	dir, prog = filepath.Join(top, "data"), filepath.Join(top, "grelotd")
	b, err := os.ReadFile(program)
	if err := errors.Join(err, os.Chmod(top, 0o755), os.Mkdir(dir, 0o755), os.WriteFile(prog, b, 0o755)); err != nil {
		t.Fatal(err)
	}
	return dir, prog
}

// folderOf is every file of a folder, with its size and when it was written.
func folderOf(t testing.TB, dir string) (all []string) {
	t.Helper()
	if err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		i, err := d.Info()
		if err == nil {
			all = append(all, fmt.Sprint(p, i.Size(), i.ModTime()))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return all
}

// "`grelotd reset messages` while the server runs": the same, after the same backup, and whoever waits hears that it has no name.
func TestReset_whileItRuns(t *testing.T) {
	t.Parallel()
	r := start(t, "")
	l := r.life()
	l.eve.reads()
	watcher := l.eve.watch(t.Context(), long)
	until(t, "eve can be woken", func() bool { return l.ann.watched("eve") })
	said := done(t, r.dir, "reset", "messages")
	if !strings.Contains(said, "1 pieces of work, 1 documents, 1 questions to the user") || aName.FindString(said) == "" {
		t.Errorf("it says\n%s", said)
	}
	l.eve.ends(watcher, "not_registered")
	l.eve.refused("not_registered", "GET", "/api/me", nil)
	l.eve.register("eve")
	if got := ask[wire.Shown](l.eve, "GET", itemPath(l.work, ""), nil); got.Item.Text != "the text of the work" || got.Item.Owner != "" {
		t.Errorf("the work is %+v", got.Item)
	}
	l.eve.refused("no_item", "GET", itemPath(l.last, ""), nil)
	r.stop()
	if log := r.log.String(); !strings.Contains(log, `"msg":"store.reset.done"`) || faults.MatchString(log) {
		t.Errorf("the log says\n%s", log)
	}
}

// "While the server is stopped, it empties talk and names and keeps work, documents, questions to the user with their words, and
// what is left": and a backup is there of what was before.
func TestReset_messages(t *testing.T) {
	t.Parallel()
	r := start(t, "")
	l := r.life()
	want := l.says(r)
	r.stop()
	said := done(t, r.dir, "reset", "messages")
	if !strings.Contains(said, "1 pieces of work, 1 documents, 1 questions to the user") || !strings.Contains(said, "2 names") {
		t.Errorf("it says\n%s", said)
	}
	name := aName.FindString(said)
	r = start(t, r.dir)
	l.eve.r, l.ann.r = r, r
	l.eve.refused("not_registered", "GET", "/api/me", nil)
	l.eve.register("eve")
	if got := ask[wire.Shown](l.eve, "GET", itemPath(l.work, ""), nil); got.Item.Text != "the text of the work" || got.Item.Owner != "" {
		t.Errorf("the work is %+v", got.Item)
	}
	l.eve.refused("no_item", "GET", itemPath(l.last, ""), nil)
	ask[wire.Posted](l.eve, "POST", itemPath(l.work, "/take"), struct{}{})
	r.stop()
	done(t, r.dir, "store", "restore", name)
	r = start(t, r.dir)
	if got := l.says(r); got != want {
		t.Error("the backup from before it: " + differs(got, want))
	}
	r.stop()

	empty := t.TempDir()
	if code, said := command(t, empty, "reset", "messages"); code != 1 || !strings.Contains(said, "nothing was emptied: there is no such file") {
		t.Errorf("without a store: %d %s", code, said)
	}
	if _, err := os.Stat(filepath.Join(empty, "sqlite-live", "grelot.db")); err == nil {
		t.Error("it has made one")
	}
}

// heavy is a store that takes some time to write, with the server stopped.
func heavy(t testing.TB) (*running, *life) {
	t.Helper()
	r := start(t, "", plainly)
	l := r.life()
	for range 12 {
		l.ann.post(wire.NewItem{Path: "/workspace/x", Title: "a large one", Document: true, Text: wire.Text(strings.Repeat("0123456789 abcdef\n", 60000))})
	}
	return r, l
}

// cut runs a command again and again and kills it later each time, until it was cut once and came to its end once. after looks at
// what is there each time.
func cut(t *testing.T, dir string, args []string, after func(whole bool)) {
	t.Helper()
	seen := map[bool]int{}
	for wait := 60 * time.Millisecond; seen[false] == 0 || seen[true] == 0; wait = wait * 7 / 4 {
		if wait > 20*time.Second {
			t.Fatalf("%v came to its end %d times and was cut %d times", args, seen[true], seen[false])
		}
		c := prepared(dir, plain(), args...)
		said := &output{}
		c.Stdout, c.Stderr = said, said
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		end := make(chan error, 1)
		go func() { end <- c.Wait() }()
		var err error
		select {
		case err = <-end:
		case <-time.After(wait):
			_ = c.Process.Kill()
			err = <-end
		}
		if exit, failed := errors.AsType[*exec.ExitError](err); failed && exit.Exited() {
			t.Fatalf("%v has failed: %v\n%s", args, err, said)
		}
		seen[err == nil]++
		after(err == nil)
		if t.Failed() {
			return
		}
	}
}

// A power cut in the middle of a backup, of a restore and of `reset messages`: after it the store is as it was or as it should
// become, and never something between.
func TestStore_cut(t *testing.T) {
	t.Parallel()
	r, l := heavy(t)
	old := l.says(r)
	r.stop()
	look := func(allowed ...string) {
		t.Helper()
		if said := done(t, r.dir, "store", "check"); !strings.Contains(said, "in order") {
			t.Fatal(said)
		}
		s := start(t, r.dir, plainly)
		got := l.says(s)
		s.stop()
		if !slices.Contains(allowed, got) {
			t.Error(differs(got, allowed[0]))
		}
		if list := done(t, r.dir, "store", "backups"); strings.Contains(list, "cannot be taken back") {
			t.Errorf("half a backup is in the list:\n%s", list)
		}
	}
	cut(t, r.dir, []string{"store", "backup"}, func(bool) { look(old) })
	name := saved(t, r.dir)
	r = start(t, r.dir, plainly)
	l.ann.r = r
	l.ann.post(wire.NewItem{Path: "/workspace/x", Title: "since the backup"})
	now := l.says(r)
	r.stop()
	cut(t, r.dir, []string{"store", "restore", name}, func(whole bool) {
		if whole {
			look(old)
		} else {
			look(now, old)
		}
	})
	emptied := false
	cut(t, r.dir, []string{"reset", "messages"}, func(whole bool) {
		s := start(t, r.dir, plainly)
		defer s.stop()
		eve := s.on("one", "eve")
		got, err := eve.send(t.Context(), "GET", itemPath(l.last, ""), nil, header{httpwire.HeaderPassive, "?1"})
		if err != nil {
			t.Fatal(err)
		}
		there := got.status == http.StatusOK
		if !there && !strings.Contains(string(got.body), "not_registered") {
			t.Errorf("%d %s", got.status, got.body)
		}
		if there && (emptied || whole) {
			t.Errorf("it was emptied: %t, and the message is there: %t", emptied || whole, there)
		}
		emptied = !there
		user := s.on("one", "look").register("look")
		work := ask[wire.Shown](user, "GET", itemPath(l.work, ""), nil)
		if (work.Item.Owner == "") != emptied || work.Item.Text != "the text of the work" {
			t.Errorf("emptied %t, and the work is %+v", emptied, work.Item)
		}
		ask[wire.Gone](user, "POST", "/api/me/leave", nil)
	})
}

// A disk that is full in the middle: the command says so, and the store is as it was. A limit for the size of a file stands for
// the disk here.
func TestStore_fullDisk(t *testing.T) {
	t.Parallel()
	r, l := heavy(t)
	want := l.says(r)
	r.stop()
	name := saved(t, r.dir)
	list := func() (all []string) {
		all, err := filepath.Glob(filepath.Join(r.dir, "backups", "grelot-2*"))
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	for _, args := range []string{"store backup", "store restore " + name, "reset messages"} {
		before := list()
		c := prepared(r.dir, "/bin/sh", "-c", "ulimit -f 4096; exec "+program+" "+args)
		if code, said := ended(t, c); code != 1 || said == "" {
			t.Errorf("%s: %d %s", args, code, said)
		}
		if left := list(); !slices.Equal(left, before) {
			t.Errorf("%s has left %v, before %v", args, left, before)
		}
		s := start(t, r.dir, plainly)
		if got := l.says(s); got != want {
			t.Errorf("after %s %s", args, differs(got, want))
		}
		s.stop()
	}
}

// The backup before a reset pushes no other out, though none by hand is to be kept, nor does one when nobody can read how many.
func TestReset_removesNoBackup(t *testing.T) {
	t.Parallel()
	r := start(t, "", plainly)
	r.register("ann")
	r.stop()
	byHand := func() int { return kept(t, r.dir, "by_hand") }
	for range 9 {
		sets(t, r.dir, `{"hour":2,"nightly":7,"by_hand":"many","by_key":3}`)
		done(t, r.dir, "store", "backup")
		time.Sleep(time.Second) // each has a second of its own in its name
	}
	if n := byHand(); n != 9 {
		t.Fatalf("with a number that nobody can read %d of nine are left", n)
	}
	sets(t, r.dir, `{"hour":2,"nightly":7,"by_hand":0,"by_key":3}`)
	done(t, r.dir, "reset", "messages")
	if n := byHand(); n != 10 {
		t.Errorf("%d backups by hand are left of ten", n)
	}
}

// kept is how many backups of a kind there are, each with a file for the people beside it.
func kept(t *testing.T, dir, kind string) (n int) {
	t.Helper()
	for line := range strings.Lines(done(t, dir, "store", "backups")) {
		if strings.Contains(line, kind) && !strings.Contains(line, "accounts") {
			n++
		}
	}
	return n
}

// sets writes the section of the backups into a store that is closed.
func sets(t *testing.T, dir, body string) {
	t.Helper()
	alter(t, dir, "insert into settings_sections(name, body, at, who, tag, was, mark) values('backups', ?1, 1, 'user', 'x', '', '') on conflict do update set body = ?1", body)
}

// alter runs a statement on a store that is closed.
func alter(t *testing.T, dir, query string, args ...any) {
	t.Helper()
	s, err := store.Open(t.Context(), peopletest.Config(dir, "v9.8.7"))
	if err != nil {
		t.Fatal(err)
	}
	err = s.DB().Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	})
	if err = errors.Join(err, s.Close(t.Context())); err != nil {
		t.Fatal(err)
	}
}

// How many backups stay is a setting, for the commands too.
func TestStore_keepsAsManyAsSet(t *testing.T) {
	t.Parallel()
	r := start(t, "", plainly)
	ann := r.register("ann")
	v := ask[struct {
		Value   json.RawMessage `json:"value"`
		Tag     string          `json:"tag"`
		Secrets json.RawMessage `json:"secrets"`
	}](ann, "GET", "/api/settings/backups", nil)
	if got := r.asPerson("PUT", "/api/settings/backups", json.RawMessage(`{"value":{"hour":2,"nightly":7,"by_hand":9,"by_key":3}}`), ifMatch(v.Tag)); got.status != http.StatusOK {
		t.Fatalf("%d %s", got.status, got.body)
	}
	r.stop()
	for range 8 {
		done(t, r.dir, "store", "backup")
		time.Sleep(time.Second) // each has a second of its own in its name
	}
	done(t, r.dir, "reset", "messages")
	if n := kept(t, r.dir, "by_hand"); n != 9 {
		t.Errorf("%d backups by hand are left of nine", n)
	}
}

// "For a day after a save with fewer, all backups stay": the command does not know when a start of the server has given that day, so it
// removes none, however long ago the save was. Nor does the server while nobody can sign in, as without its key file or the accounts, and
// for a day after that, over a start too, since most often a start ends it. The store has its backup of the night all the while.
func TestBackups_stay(t *testing.T) {
	for name, file := range map[string]string{"without the key file": "keys/grelot.key", "without the accounts": "sqlite-live/accounts.db"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := start(t, "", plainly)
			r.stop()
			if err := os.RemoveAll(filepath.Join(r.dir, "backups")); err != nil { // so that one is due at the next start
				t.Fatal(err)
			}
			for range 2 {
				saved(t, r.dir)
				time.Sleep(time.Second) // their names have the second
			}
			s, err := store.Open(t.Context(), peopletest.Config(r.dir, "v9.8.7-test"))
			if err != nil {
				t.Fatal(err)
			}
			err = s.DB().Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
				_, err := s.Settings().Backups.Change(ctx, tx, "user", func(b *backupapi.Settings) error { b.ByHand = 1; return nil })
				if err == nil {
					ago := time.Now().Add(-72 * time.Hour).UnixMilli()
					_, err = tx.ExecContext(ctx, "insert or replace into settingsapi_shorter values('backups', ?1, ?1)", ago)
				}
				return err
			})
			accounts, lost := s.Files().DB(people.FileName)
			if err = errors.Join(err, lost); err == nil { // somebody has an authenticator app, which needs the key
				err = accounts.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
					_, err := tx.ExecContext(ctx, "insert into access_totp(user_id, sealed, last_step) select id, 'sentinel', 0 from access_users")
					return err
				})
			}
			if err = errors.Join(err, s.Close(t.Context())); err != nil {
				t.Fatal(err)
			}
			saved(t, r.dir)
			if n := kept(t, r.dir, "by_hand"); n != 3 {
				t.Errorf("of the two backups and the one that the command has made there are %d", n)
			}

			file, away := filepath.Join(r.dir, file), filepath.Join(r.dir, "away")
			if err := os.Rename(file, away); err != nil {
				t.Fatal(err)
			}
			r = start(t, r.dir, plainly)
			until(t, "the store has its backup of the night", func() bool { return kept(t, r.dir, "nightly") == 1 })
			r.stop() // what the night removes is gone then
			if n := kept(t, r.dir, "by_hand"); n != 3 {
				t.Errorf("nobody can sign in, and of the three there are %d", n)
			}
			if err := os.Rename(away, file); err != nil {
				t.Fatal(err)
			}
			r = start(t, r.dir, plainly)
			r.makes()
			time.Sleep(time.Second)
			r.makes() // once the one before is over, and with it what that one removes
			until(t, "the file is back, and all of them stay for a day", func() bool { return kept(t, r.dir, "by_hand") == 5 })
			r.stop()
			ago := time.Now().Add(-25 * time.Hour).UTC().Format(time.RFC3339)
			if err := os.WriteFile(filepath.Join(r.dir, "sqlite-live", "keep-all.json"), []byte(`{"over":"`+ago+`"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			r = start(t, r.dir, plainly)
			r.makes()
			until(t, "after that day the older ones go by the number", func() bool { return kept(t, r.dir, "by_hand") == 1 })
		})
	}
}

// makes asks for a backup by hand, which is refused while another one is made.
func (r *running) makes() {
	r.t.Helper()
	until(r.t, "a backup is made, once that of the night is", func() bool { return r.asPerson("POST", "/api/backups/make", nil).status == http.StatusAccepted })
}
