//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/access/accessadmin"
	"github.com/cplieger/go/core/lifecycle"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/server"
	"github.com/cplieger/grelot/internal/store"
)

// keyWait is how long a start waits for the server before it to let go of the key.
const keyWait = 10 * time.Second

const stageStart = "start"

// serve opens the store and the ports, and answers calls until ctx ends or the store has to be opened again.
// stage says where an error comes from.
// again is true when somebody has asked for a new start, which brings a backup back.
func serve(ctx context.Context, c config, level *slog.LevelVar, version string) (again bool, stage string, err error) {
	run, end := context.WithCancel(ctx)
	defer end()
	var asked atomic.Bool
	app := lifecycle.Config{}
	if err = open(run, &app, c, level, version, func() { asked.Store(true); end() }); err == nil {
		err = lifecycle.Run(run, app)
		return asked.Load() && err == nil && ctx.Err() == nil, lifecycle.Stage(err), err
	}
	for _, end := range slices.Backward(app.Close) {
		err = errors.Join(err, end(context.WithoutCancel(ctx)))
	}
	return false, stageStart, err
}

// open opens what the server needs, and puts into app what runs, and what ends with it.
func open(ctx context.Context, app *lifecycle.Config, c config, level *slog.LevelVar, version string, restart func()) error {
	settings := people.NewSettings(nil)
	files := store.Config{Dir: c.dir, Key: c.keyFile, Version: version, Beside: []sqlitestore.File{settings.File()}}
	d, err := openStore(ctx, files)
	if d.files != nil {
		app.Close = append(app.Close, d.files.Close)
	}
	if err != nil {
		return openError(err)
	}
	key, err := openKey(ctx, c.keyFile, d.accounts)
	if err != nil {
		return err
	}
	app.Close = append(app.Close, func(context.Context) error { return key.Close() })
	var who *people.People
	if d.accounts != nil {
		if who, err = people.Open(ctx, people.Config{Settings: settings, DB: d.accounts, Key: key.sealer()}); err != nil {
			return err
		}
		app.Close = append(app.Close, who.Close)
	}
	marks := key.sealer()
	if marks == nil {
		marks = sealed.NewEphemeral() // for repeats and pages, until the next start
	}
	srv, err := server.New(server.Config{Store: d.store, Backups: d.backups, Data: d.data, Restart: restart, Level: level, People: who, Sealer: marks, KeyGone: key.gone, Version: version})
	if err != nil {
		return err
	}
	ports, err := httpserver.OpenPorts(ctx, &httpserver.PortsConfig{
		Name: "grelot", DataDir: c.dir, Addrs: c.addrs, Settings: settings.Reach(), Metrics: srv.Metrics(), Healthz: srv.Healthz(), Readyz: srv.Readyz(),
	})
	if err != nil {
		return err
	}
	settings.Behind(ports)
	asked, err := openCommands(socket(c.dir), d.store, who, srv, files, key.anew)
	if err != nil { // the server can do without
		slog.Error("admin.open.failed", "error", err.Error())
	}
	at := ports.Addrs()
	slog.Info("server.started", "version", version, "addr", at.HTTPS, "plain_addr", at.Plain, "ops_addr", at.Ops)
	accessadmin.LogSetup(ctx, nil, who.Accounts(), "docker exec grelot /"+program, "https://<this machine>:29250")
	app.Drain = srv.Stop
	app.Parts = []lifecycle.Part{
		{Name: "ports", Run: func(ctx context.Context) error { return ports.Run(ctx, srv.Site()) }},
		{Name: "clock", Run: srv.Run},
	}
	if asked != nil {
		app.Parts = append(app.Parts, lifecycle.Part{Name: "admin", Run: asked.run, Optional: true})
	}
	return nil
}

// data is what lies on the disk, each nil when it is lost.
type data struct {
	files    *store.Files
	store    *store.Store
	accounts *sqlitestore.DB
	backups  *backup.Backups
	data     backup.Config // of the backups
}

// openStore takes a backup back when a person has asked for that, and opens the files. Of one that is lost it says in the log what
// helps: the server never puts something else in its place, and the other one works.
func openStore(ctx context.Context, c store.Config) (d data, err error) {
	var open atomic.Pointer[sqlitestore.Set]
	d.data = c.Backup(open.Load)
	if d.backups, err = backup.New(d.data); err != nil {
		return d, err
	}
	if err = d.backups.CarryOut(ctx); err != nil { // nothing has changed then
		slog.Warn("store.restore.failed", "error", err.Error())
	}
	lost := func(file string, err error) error {
		if !store.Lost(err) {
			return err
		}
		slog.Error("store.open.failed", "file", file, "error", err.Error(), "helps", explain(err)+" Nothing was put in its place. To begin anew: grelotd store reset "+file)
		return nil
	}
	if d.files, err = store.OpenFiles(ctx, c); err != nil {
		return d, lost(store.FileName, err)
	}
	open.Store(d.files.Set)
	if d.accounts, err = d.files.DB(people.FileName); err != nil && lost(people.FileName, err) != nil {
		return d, err
	}
	if d.store, err = d.files.Store(ctx); err != nil {
		return d, lost(store.FileName, err)
	}
	switch last, asked, err := d.backups.Last(ctx); {
	case err != nil:
		slog.Warn("store.restore.unknown", "error", err.Error())
	case asked && last.Ended.After(d.store.Ran()): // the start before this one could not know of it
		slog.Info("store.restore.ended", "names", last.Names, "back", last.Back, "refused", last.Refused, "at", last.Ended)
	}
	return d, nil
}

// ownKey is the server's own key. It lies in a folder that is readable for the server alone, and is in no backup.
type ownKey struct {
	*sealed.KeyFile
	people *sqlitestore.DB // what is sealed with it
	turn   sync.Mutex
	gone   bool
}

// openKey opens the key, which the first start makes. One that is gone is made anew only while nothing is sealed with it: the disk
// it lies on can come back, and only a person knows that it does not.
func openKey(ctx context.Context, file string, accounts *sqlitestore.DB) (*ownKey, error) {
	ctx, cancel := context.WithTimeout(ctx, keyWait)
	defer cancel()
	k := &ownKey{people: accounts}
	var err error
	if k.KeyFile, err = sealed.OpenKeyFile(ctx, file); err != nil {
		return nil, fmt.Errorf("the key in %s cannot be used: %w", filepath.Dir(file), err)
	}
	if k.Sealer().KeyIDs().Current != "" {
		return k, nil
	}
	n, err := k.sealed(ctx)
	if k.gone = err != nil || n > 0; k.gone {
		slog.Error("key.file.missing", "file", file, "sealed", n, "helps", "put the file back and start the server again. If it is lost for good: grelotd admin new-key")
		return k, nil
	}
	if err = k.Create(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("no key can be made in %s: %w", filepath.Dir(file), err), k.Close())
	}
	return k, nil
}

func (k *ownKey) sealed(ctx context.Context) (int, error) {
	if k.people == nil {
		return 0, errors.New("the accounts are not open")
	}
	return people.Sealed(ctx, k.people)
}

// sealer is nil while the key is gone.
func (k *ownKey) sealer() *sealed.Sealer {
	if k.gone {
		return nil
	}
	return k.Sealer()
}

// anew makes another key for good, for a person who says that the old one is lost. It counts what has to be given again. The server
// goes by it from its next start on.
func (k *ownKey) anew(ctx context.Context) (int64, error) {
	k.turn.Lock()
	defer k.turn.Unlock()
	if k.Sealer().KeyIDs().Current != "" {
		return 0, accessadmin.ErrKeyThere
	}
	n, err := k.sealed(ctx)
	if err == nil {
		err = k.Create(ctx)
	}
	return int64(n), err
}

// openError says what to do about a store that does not open, where waiting for a person would not help.
func openError(err error) error {
	for _, known := range []struct {
		is   error
		says string
	}{
		{sqlitestore.ErrLocked, "another grelot server has this folder open: stop it first, or give this one a folder of its own"},
		{sqlitestore.ErrNetworkFolder, "the folder is on a network, where the store does not work: give it one on a disk of this machine"},
		{sqlitestore.ErrNewer, "a newer grelot has written the store: start that version"},
		{sqlitestore.ErrForeign, "somebody has changed this backup: put another one back"},
	} {
		if errors.Is(err, known.is) {
			return fmt.Errorf("%s (%w)", known.says, err)
		}
	}
	says := explain(err)
	if strings.Contains(says, err.Error()) {
		return errors.New(says)
	}
	return fmt.Errorf("%s (%w)", says, err)
}
