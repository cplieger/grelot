//go:build linux

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cplieger/access/accessadmin"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/people/peopletest"
	"github.com/cplieger/grelot/internal/store"
)

// keyLab is a server's folder with a person who has an authenticator app, so that something is sealed.
type keyLab struct {
	*ownKey
	t     *testing.T
	files *store.Files
	path  string
}

func newKeyLab(t *testing.T) *keyLab {
	t.Helper()
	dir := t.TempDir()
	peopletest.Tables(t, dir, "test")
	files, err := store.OpenFiles(t.Context(), peopletest.Config(dir, "test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close(context.WithoutCancel(t.Context())) })
	l := &keyLab{t: t, files: files, path: filepath.Join(dir, "keys", "grelot.key")}
	l.starts("")
	accounts, err := files.DB(people.FileName)
	if err != nil {
		t.Fatal(err)
	}
	peopletest.Person(t, accounts)
	if err := accounts.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert into access_totp(user_id, sealed, last_step) select id, 'sentinel', 0 from access_users")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return l
}

// starts opens the key as a start of the server does, and looks what is wrong then.
func (l *keyLab) starts(want string) {
	l.t.Helper()
	if l.ownKey != nil {
		if err := l.Close(); err != nil {
			l.t.Fatal(err)
		}
	}
	var err error
	if l.ownKey, err = openKey(l.t.Context(), l.path, l.files); err != nil {
		l.t.Fatal(err)
	}
	l.is("at the start", want)
	if has := l.sealer() != nil; has != (want == "") {
		l.t.Errorf("with %q the server has a key: %t", want, has)
	}
}

// looks looks again while the server runs.
func (l *keyLab) looks(want string) {
	l.t.Helper()
	l.look(l.t.Context())
	l.is("while it runs", want)
}

func (l *keyLab) is(when, want string) {
	l.t.Helper()
	is := ""
	if c := l.stand.Load(); c != nil {
		is = c.Code
	}
	if is != want {
		l.t.Errorf("%s the key file is %q, want %q", when, is, want)
	}
}

// file is what lies there, and lies puts something else there, or nothing.
func (l *keyLab) file() []byte {
	l.t.Helper()
	b, err := os.ReadFile(l.path)
	if err != nil {
		l.t.Fatal(err)
	}
	return b
}

func (l *keyLab) lies(b []byte) {
	l.t.Helper()
	err := os.Remove(l.path)
	if b != nil {
		err = os.WriteFile(l.path, b, 0o600)
	} else if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err != nil {
		l.t.Fatal(err)
	}
}

func (l *keyLab) newKey(want int, refused error) {
	l.t.Helper()
	if n, err := l.anew(l.t.Context()); n != want || !errors.Is(err, refused) {
		l.t.Errorf("new-key answers %d, %v, want %d, %v", n, err, want, refused)
	}
}

// another is the key file of another server.
func another(t *testing.T) []byte {
	t.Helper()
	of := filepath.Join(t.TempDir(), "other.key")
	other, err := sealed.OpenKeyFile(t.Context(), of)
	if err == nil {
		err = errors.Join(other.Create(t.Context()), other.Close())
	}
	b, unread := os.ReadFile(of)
	if err = errors.Join(err, unread); err != nil {
		t.Fatal(err)
	}
	return b
}

// What counts at a start is the key that the server then has: another file can lie in its place before anybody has looked at it.
func TestKey_isTheOneHeld(t *testing.T) {
	l := newKeyLab(t)
	right := l.ownKey.file.Sealer().KeyIDs().Current
	files := [][]byte{another(t), l.file()}
	ctx, stop := context.WithCancel(t.Context())
	over := make(chan error, 1)
	go func() {
		for i := 0; ctx.Err() == nil; i++ {
			if err := errors.Join(os.WriteFile(l.path+".next", files[i%2], 0o600), os.Rename(l.path+".next", l.path)); err != nil {
				over <- err
				return
			}
			time.Sleep(time.Millisecond)
		}
		over <- nil
	}()
	for range 200 {
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		var err error
		if l.ownKey, err = openKey(t.Context(), l.path, l.files); err != nil {
			t.Fatal(err)
		}
		if s := l.sealer(); s != nil && s.KeyIDs().Current != right {
			t.Fatal("the server goes by the key of another one")
		}
	}
	stop()
	if err := <-over; err != nil {
		t.Error(err)
	}
}

// The end of the server waits for the command that is at work with the key.
func TestKey_closes(t *testing.T) {
	l := newKeyLab(t)
	l.turn.Lock()
	closed := make(chan error, 1)
	go func() { closed <- l.Close() }()
	select {
	case <-closed:
		t.Error("it takes the key away from the command")
		l.turn.Unlock()
		return
	case <-time.After(50 * time.Millisecond):
	}
	l.turn.Unlock()
	if err := <-closed; err != nil {
		t.Error(err)
	}
}

// Each of the five, at the start and while the server runs, and the way back from each.
func TestKey(t *testing.T) {
	l := newKeyLab(t)
	own, garbage, foreign := l.file(), []byte("sentinel: no key"), another(t)

	l.starts("")
	for name, b := range map[string][]byte{"nothing": nil, "garbage": garbage, "the key of another server": foreign} {
		l.lies(b)
		l.looks("key_file_gone")
		if l.sealer() == nil {
			t.Errorf("with %s in its place the server has lost the key that it had", name)
		}
		l.lies(own)
		l.looks("")
	}
	l.newKey(0, accessadmin.ErrKeyThere)

	l.lies(nil)
	l.starts("key_file_missing")
	l.lies(foreign)
	l.looks("key_file_foreign")
	l.starts("key_file_foreign")
	l.newKey(0, accessadmin.ErrKeyThere)
	l.lies(garbage)
	l.looks("key_file_unusable")
	l.lies(own)
	l.looks("key_file_unusable") // it goes by it from its next start on
	l.starts("")

	l.lies(garbage)
	l.starts("key_file_unusable")
	if r, _ := l.stand.Load().Facts.Text("reason"); r != "damaged" {
		t.Errorf("the reason is %q", r)
	}
	l.lies(nil)
	l.looks("key_file_missing")
	l.newKey(1, nil)
	later := l.file()
	l.newKey(0, accessadmin.ErrKeyThere)
	l.starts("")

	time.Sleep(10 * time.Millisecond) // the store has the day of each key
	l.lies(own)
	l.looks("key_file_gone")
	l.starts("key_file_older")
	if at, _ := l.stand.Load().Facts.Instant("later_key_at"); time.Since(at) > time.Minute || at.IsZero() {
		t.Errorf("the later key is of %v", at)
	}
	l.lies(later)
	l.starts("")
	l.lies(own)
	l.starts("key_file_older")
	l.newKey(1, nil)
	l.starts("")
}
