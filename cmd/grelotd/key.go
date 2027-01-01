//go:build linux

package main

import (
	"cmp"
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
}

// openKey opens the key, which the first start makes. One that is gone is made anew only while nothing is sealed with it: the disk
// it lies on can come back, and only a person knows that it does not. With any other than the right one nothing is opened or sealed.
func openKey(ctx context.Context, path string, files *store.Files) (*ownKey, error) {
	k := &ownKey{path: path, files: files}
	failed := k.open(ctx)
	c, fits, unsure := k.state(ctx, failed)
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

// open opens the file for good, in the place of the one that was open before.
func (k *ownKey) open(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, keyWait)
	defer cancel()
	err := k.Close()
	if err == nil {
		k.file, err = sealed.OpenKeyFile(ctx, k.path)
	}
	return err
}

// Close lets go of the key.
func (k *ownKey) Close() error {
	if k.file == nil {
		return nil
	}
	return k.file.Close()
}

// state says how the key file stands, as the condition of what is wrong with it: without a code nothing is. While the server goes by the
// right key, any other file in its place is one that has gone. failed is why it could not be opened for good. fits is what the store
// knows of it, and unsure why it could not be asked, or not all of it.
func (k *ownKey) state(ctx context.Context, failed error) (c health.Condition, fits sqlitestore.Key, unsure error) {
	wrong := func(code string) {
		c = health.Condition{Code: code, Level: health.LevelProblem}
		c.Facts.SetText("path", health.Text(k.path))
	}
	lies, err := sealed.OpenKeyFileReadOnly(ctx, k.path, sealed.WithLogger(slog.New(slog.DiscardHandler))) // who else can read it was said at the start
	if k.right {
		if err != nil || lies.KeyIDs().Current != k.file.Sealer().KeyIDs().Current {
			wrong(health.KeyFileGone().Name)
		}
		return c, fits, nil
	}
	fits, unsure = k.fits(ctx, lies)
	switch err = cmp.Or(failed, err); {
	case errors.Is(err, sealed.ErrNoKey):
		wrong(health.KeyFileMissing().Name)
	case err != nil:
		wrong(health.KeyFileUnusable().Name)
		c.Facts.SetText("reason", health.Text(sealed.UnusableReason(err)))
	case fits.Foreign:
		wrong(health.KeyFileForeign().Name)
	case !fits.Newer.IsZero():
		wrong(health.KeyFileOlder().Name)
		c.Facts.SetInstant("later_key_at", fits.Newer)
	}
	return c, fits, unsure
}

// fits says how much is sealed, and whether with the key that lies there.
func (k *ownKey) fits(ctx context.Context, lies *sealed.Opener) (sqlitestore.Key, error) {
	if k.files == nil {
		return sqlitestore.Key{}, errors.New("the store is not open")
	}
	ctx, cancel := context.WithTimeout(ctx, keyWait)
	defer cancel()
	return k.files.CheckKey(ctx, lies)
}

// watch looks at the file again and again until ctx ends, and waits for no disk that hangs.
func (k *ownKey) watch(ctx context.Context) error {
	t := time.NewTicker(keyLook)
	defer t.Stop()
	for {
		select {
		case <-t.C:
		case <-ctx.Done():
			return nil
		}
		done := make(chan struct{})
		go func() { k.look(ctx); close(done) }()
		select {
		case <-done:
		case <-ctx.Done():
			return nil
		}
	}
}

// look notes how the file stands now. When the right one is back and the server has begun without it, that is still wrong: it goes by it
// from its next start on.
func (k *ownKey) look(ctx context.Context) {
	c, _, _ := k.state(ctx, nil)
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
	c, fits, err := k.state(ctx, nil)
	if !k.made { // else only the store has to hear of it
		missing := c.Code == health.KeyFileMissing().Name
		if !missing && c.Code != health.KeyFileOlder().Name {
			return 0, accessadmin.ErrKeyThere
		}
		if !missing || err == nil { // a new one is made only where all that is sealed can be counted
			err = k.open(ctx)
		}
		if err == nil && missing {
			err = k.file.Create(ctx)
		}
		k.made = err == nil
	}
	if k.made { // until the store knows it, the command can be sent again
		err = k.files.NewKey(ctx, k.file.Sealer())
		k.made = err != nil
	}
	return fits.Sealed, err
}
