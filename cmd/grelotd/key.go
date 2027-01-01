//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/access/accessadmin"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/store"
)

const (
	// keyWait is how long a start waits for the server before it to let go of the key, and then for the look at what is sealed with it.
	keyWait = 10 * time.Second
	// keyLook is the time from one look at the key file to the next.
	keyLook = time.Minute
)

// ownKey is the server's own key, and how its file stands. That lies in a folder that is readable for the server alone, and is in no
// backup.
type ownKey struct {
	file  *sealed.KeyFile // nil when it cannot be opened
	files *store.Files    // what is sealed with it, nil when they are not open
	stand atomic.Pointer[health.Condition]
	path  string
	turn  sync.Mutex
	right bool // the server goes by the right key, from its start on
	made  bool // a person goes on with another one, which the store may not know yet
	lost  int  // how much no longer opens with that
}

// openKey opens the key, which the first start makes. One that is gone is made anew only while nothing is sealed with it: the disk
// it lies on can come back, and only a person knows that it does not. With any other than the right one nothing is opened or sealed.
func openKey(ctx context.Context, path string, files *store.Files) (*ownKey, error) {
	k := &ownKey{path: path, files: files}
	c, fits, unsure := k.open(ctx)
	if ctx.Err() != nil {
		return nil, errors.Join(ctx.Err(), k.Close())
	}
	if unsure != nil {
		slog.Warn("key.file.unchecked", "file", path, "error", unsure.Error())
	}
	switch c.Code {
	case "":
		k.right = true
		return k, nil
	case health.KeyFileForeign().Name:
		slog.Error("key.file.foreign", "file", path, "sealed", fits.Sealed, "detail", "This is the key of another server. Put the right file in its place and start the server again. If that is lost for good, move this one away, start the server again, and then: grelotd admin new-key.")
	case health.KeyFileMissing().Name:
		if unsure == nil && fits.Sealed == 0 {
			err := k.file.Create(ctx)
			if err == nil {
				err = files.NewKey(ctx, k.file.Sealer()) // or a foreign file before the next start would be taken for the right one
			}
			if err != nil {
				return nil, errors.Join(fmt.Errorf("no key can be made in %s: %w", filepath.Dir(path), err), k.Close())
			}
			k.right = true
			return k, nil
		}
		slog.Error("key.file.missing", "file", path, "sealed", fits.Sealed, "detail", "Put the file back and start the server again. If it is lost for good: grelotd admin new-key.")
	}
	k.stand.Store(&c)
	return k, nil
}

// open opens the file for good, in the place of the one that was open before, and says how the key stands that the server has now: by
// that one, for another file can lie there already.
func (k *ownKey) open(ctx context.Context) (health.Condition, sqlitestore.Key, error) {
	within, cancel := context.WithTimeout(ctx, keyWait)
	defer cancel()
	var has *sealed.Sealer
	err := k.letGo()
	if err == nil {
		if k.file, err = sealed.OpenKeyFile(within, k.path); err == nil {
			has = k.file.Sealer()
		}
	}
	if err != nil { // the condition has only the kind of it
		slog.Error("key.file.unusable", "file", k.path, "error", err.Error())
	}
	return k.state(ctx, has, err)
}

// Close lets go of the key, after the command that is at work with it.
func (k *ownKey) Close() error {
	k.turn.Lock()
	defer k.turn.Unlock()
	return k.letGo()
}

func (k *ownKey) letGo() error {
	if k.file == nil {
		return nil
	}
	return k.file.Close()
}

// names has the names of the keys of a file.
type names interface{ KeyIDs() sealed.KeyIDs }

// state says how the key stands that a file gave, as the condition of what is wrong with it: without a code nothing is. failed is why it
// gave none. fits is what the store knows of it, and unsure why it could not be asked, or not all of it.
func (k *ownKey) state(ctx context.Context, has names, failed error) (c health.Condition, fits sqlitestore.Key, unsure error) {
	fits, unsure = k.fits(ctx, has)
	switch {
	case errors.Is(failed, sealed.ErrNoKey), failed == nil && has.KeyIDs().Current == "":
		c = k.wrong(health.KeyFileMissing())
	case failed != nil:
		c = k.wrong(health.KeyFileUnusable())
		c.Facts.SetText("reason", health.Text(sealed.UnusableReason(failed)))
	case fits.Foreign:
		c = k.wrong(health.KeyFileForeign())
	case !fits.Newer.IsZero():
		c = k.wrong(health.KeyFileOlder())
		c.Facts.SetInstant("later_key_at", fits.Newer)
	}
	return c, fits, unsure
}

func (k *ownKey) wrong(is health.Code) health.Condition {
	c := health.Condition{Code: is.Name, Level: health.LevelProblem}
	c.Facts.SetText("path", health.Text(k.path))
	return c
}

// fits says how much is sealed, and whether with that key.
func (k *ownKey) fits(ctx context.Context, has names) (sqlitestore.Key, error) {
	if k.files == nil {
		return sqlitestore.Key{}, errors.New("the store is not open")
	}
	ctx, cancel := context.WithTimeout(ctx, keyWait)
	defer cancel()
	return k.files.CheckKey(ctx, has)
}

// watch looks at the file again and again until ctx ends, and waits for no disk that hangs. beside is what it looks at with it.
func (k *ownKey) watch(ctx context.Context, beside func()) error {
	t := time.NewTicker(keyLook)
	defer t.Stop()
	for {
		select {
		case <-t.C:
		case <-ctx.Done():
			return nil
		}
		done := make(chan struct{})
		go func() { k.look(ctx); beside(); close(done) }()
		select {
		case <-done:
		case <-ctx.Done():
			return nil
		}
	}
}

// look notes how the file stands now. While the server goes by the right key, any other file in its place is one that has gone. When the
// right one is back and the server has begun without it, that is still wrong: it goes by it from its next start on.
func (k *ownKey) look(ctx context.Context) {
	lies, err := sealed.OpenKeyFileReadOnly(ctx, k.path, sealed.WithLogger(slog.New(slog.DiscardHandler))) // who else can read it was said at the start
	var c health.Condition
	if !k.right {
		c, _, _ = k.state(ctx, lies, err)
	} else if err != nil || lies.KeyIDs().Current != k.file.Sealer().KeyIDs().Current {
		c = k.wrong(health.KeyFileGone())
	}
	switch {
	case ctx.Err() != nil:
	case c.Code != "":
		k.stand.Store(&c)
	case k.right:
		k.stand.Store(nil)
	}
}

// sealer is nil while the server does not have the right key.
func (k *ownKey) sealer() *sealed.Sealer {
	if !k.right {
		return nil
	}
	return k.file.Sealer()
}

// anew has the server go on with another key for good, for a person who says that the right one is lost: with that of a file from before,
// where one lies there, or with a new one. It counts what has to be given again. The server goes by it from its next start on.
func (k *ownKey) anew(ctx context.Context) (int, error) {
	k.turn.Lock()
	defer k.turn.Unlock()
	if k.right {
		return 0, accessadmin.ErrKeyThere
	}
	var err error
	if !k.made { // else only the store has to hear of it
		var c health.Condition
		var fits sqlitestore.Key
		switch c, fits, err = k.open(ctx); c.Code {
		case health.KeyFileOlder().Name:
			err = nil
		case health.KeyFileMissing().Name:
			if err == nil { // a new one is made only where all that is sealed can be counted
				err = k.file.Create(ctx)
			}
		default:
			return 0, accessadmin.ErrKeyThere
		}
		k.made, k.lost = err == nil, fits.Sealed
	}
	if k.made { // until the store knows it, the command can be sent again
		err = k.files.NewKey(ctx, k.file.Sealer())
		k.made = err != nil
	}
	return k.lost, err
}
