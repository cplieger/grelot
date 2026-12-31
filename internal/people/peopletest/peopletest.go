//go:build linux

// Package peopletest puts a person and the keys of machines into the accounts, for tests that are about something else than how
// they get there.
package peopletest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/access"
	"github.com/cplieger/access/accessdb"
	"github.com/cplieger/access/accesstest"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/store"
)

// Name is who the person signs in as.
const Name = "me@home.example"

func secret(of string) string {
	sum := sha256.Sum256([]byte("sentinel " + of))
	return hex.EncodeToString(sum[:])
}

// secrets are the password and the recovery code of the person, whose hashes take a while.
var secrets = sync.OnceValues(func() (access.Hash, error) {
	h, err := access.NewHasher(access.HasherConfig{})
	if err != nil {
		return access.Hash{}, err
	}
	return h.Hash(context.Background(), secret("password"))
})

// Person makes the person, unless there is one, and has them sign in now.
func Person(t testing.TB, db *sqlitestore.DB) *http.Cookie {
	t.Helper()
	ctx, accounts, now := t.Context(), accesstest.Direct(accessdb.New(db)), time.Now()
	who, found, err := accounts.UserByUsername(ctx, Name)
	if err == nil && !found {
		var hash access.Hash
		if hash, err = secrets(); err == nil {
			who = &access.User{Username: Name, Owner: true, Enabled: true, PasswordHash: hash, WebAuthnHandle: access.GenerateWebAuthnHandle(), CreatedAt: now, UpdatedAt: now}
			err = accounts.CreateUser(ctx, who)
		}
		if err == nil {
			err = accounts.SetRecoveryCode(ctx, access.RecoveryCode{UserID: who.ID, Hash: hash, CreatedAt: now})
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	return SignedIn(t, db, "now", now)
}

// Cookie is that of a sign-in with a name.
func Cookie(name string) *http.Cookie {
	return &http.Cookie{Name: "__Host-grelot_session", Value: secret("session " + name)} //nolint:gosec // what a browser sends has no more
}

// SignedIn has the person sign in at a time, and gives the cookie of that. The name tells it from other times.
func SignedIn(t testing.TB, db *sqlitestore.DB, name string, at time.Time) *http.Cookie {
	t.Helper()
	accounts, cookie := accesstest.Direct(accessdb.New(db)), Cookie(name)
	who, found, err := accounts.UserByUsername(t.Context(), Name)
	if _, known, _ := accounts.SessionByHash(t.Context(), access.SessionHash(cookie.Value)); known {
		return cookie
	}
	if err == nil && found {
		err = accounts.CreateSession(t.Context(), &access.Session{
			ID: secret("session number " + name)[:32], UserID: who.ID, TokenHash: access.SessionHash(cookie.Value), AuthMethod: access.MethodPassword, MultiFactor: true,
			CreatedAt: at, AuthTime: at, LastActivity: time.Now(), TrustedDevice: true,
		})
	}
	if err != nil || !found {
		t.Fatalf("nobody signs in: %v", err)
	}
	return cookie
}

// KeyOf is the key that a machine gets by [Key].
func KeyOf(machine string) string { return "grelot_" + secret("key of "+machine) }

// Key gives a machine its key.
func Key(t testing.TB, db *sqlitestore.DB, machine string) string {
	t.Helper()
	accounts, key := accesstest.Direct(accessdb.New(db)), KeyOf(machine)
	who, found, err := accounts.UserByUsername(t.Context(), Name)
	if err == nil && found {
		_, known, _ := accounts.APIKeyByHash(t.Context(), access.APIKeyHash(key))
		if known {
			return key
		}
		err = accounts.CreateAPIKey(t.Context(), &access.Key{
			UserID: who.ID, Label: machine, Rights: []string{people.Use}, KeyHash: access.APIKeyHash(key), KeyPrefix: key[:8], KeySuffix: key[len(key)-4:], CreatedAt: time.Now(),
		})
	}
	if err != nil || !found {
		t.Fatalf("no key for %s: %v", machine, err)
	}
	return key
}

// Config is that of a server on a folder.
func Config(dir, version string) store.Config {
	return store.Config{Dir: dir, Version: version, Beside: []sqlitestore.File{people.NewSettings(nil).File()}}
}

// tables are the files of a store with nothing in it, by the version that made them.
var tables = struct {
	of map[string]map[string][]byte
	mu sync.Mutex
}{of: map[string]map[string][]byte{}}

// Tables puts the files of an empty store into a folder without any. They are made once for each version: to make them takes most of
// the time of a short test, under the race detector above all.
func Tables(t testing.TB, dir, version string) {
	t.Helper()
	if there, err := os.ReadDir(dir); err != nil || len(there) > 0 {
		return
	}
	files, err := of(version)
	live := filepath.Join(dir, "sqlite-live")
	if err == nil {
		err = os.Mkdir(live, 0o700)
	}
	for name, content := range files {
		if err == nil {
			err = os.WriteFile(filepath.Join(live, name), content, 0o600)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
}

func of(version string) (files map[string][]byte, err error) {
	tables.mu.Lock()
	defer tables.mu.Unlock()
	if tables.of[version] == nil {
		tables.of[version], err = made(version)
	}
	return tables.of[version], err
}

func made(version string) (files map[string][]byte, err error) {
	dir, err := os.MkdirTemp("", "grelot")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	c := Config(dir, version)
	c.Logger = slog.New(slog.DiscardHandler)
	set, err := store.OpenFiles(context.Background(), c)
	if err != nil {
		return nil, err
	}
	err, files = set.Close(context.Background()), map[string][]byte{}
	for _, name := range []string{store.FileName + ".db", store.PeopleName + ".db"} {
		if err == nil {
			files[name], err = os.ReadFile(filepath.Join(dir, "sqlite-live", name))
		}
	}
	return files, err
}

// Seed makes the data of a server that somebody has set up, who has just signed in, and gives these machines their keys.
func Seed(t testing.TB, dir, version string, machines ...string) {
	t.Helper()
	Tables(t, dir, version)
	files, err := store.OpenFiles(t.Context(), Config(dir, version))
	if err != nil {
		t.Fatal(err)
	}
	db, err := files.DB(people.FileName)
	if err != nil {
		t.Fatal(err)
	}
	Person(t, db)
	for _, machine := range machines {
		Key(t, db, machine)
	}
	if err := files.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}
