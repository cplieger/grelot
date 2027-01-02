//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"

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

// The stages of a start, as app.start.failed names them.
const (
	stageState = "state"
	stageSetup = "setup"
	stagePorts = "ports"
)

// serve opens the store and the ports, and answers calls until ctx ends or the store has to be opened again. It writes how it ended,
// and code is what the program ends with. again is true when somebody has asked for a new start, which brings a backup back.
func serve(ctx context.Context, c config, version string) (again bool, code int) {
	run, end := context.WithCancel(ctx)
	defer end()
	var asked atomic.Bool
	app := lifecycle.Config{}
	stage, err := open(run, &app, c, version, func() { asked.Store(true); end() })
	if err != nil {
		end()
		err = errors.Join(err, lifecycle.Run(run, app)) // no part is there yet, and what is open has as long to close as in a stop
		if ctx.Err() != nil {
			slog.Info("app.start.cancelled", "stage", stage, "error", err.Error())
			return false, 0
		}
		slog.Error("app.start.failed", "stage", stage, "error", err.Error())
		return false, 1
	}
	err = lifecycle.Run(run, app)
	switch stage = lifecycle.Stage(err); {
	case err == nil && asked.Load() && ctx.Err() == nil:
		return true, 0
	case err == nil:
		slog.Info("app.stop.finished")
		return false, 0
	case stage == "stop":
		slog.Error("app.stop.failed", "stage", stage, "error", err.Error())
	default:
		slog.Error("app.run.failed", "stage", stage, "error", err.Error())
	}
	return false, 1
}

// open opens what the server needs, and puts into app what runs, and what ends with it. stage says where an error comes from.
func open(ctx context.Context, app *lifecycle.Config, c config, version string, restart func()) (stage string, err error) {
	settings := people.NewSettings(nil)
	var running atomic.Pointer[server.Server]
	files := store.Config{Dir: c.dir, Key: c.keyFile, Place: store.Mounts, Version: version, Beside: []sqlitestore.File{settings.File()}}
	d, err := openStore(ctx, files, func() bool { s := running.Load(); return s == nil || s.KeepsBackups() })
	if d.files != nil {
		app.Close = append(app.Close, d.files.Close)
	}
	if err != nil {
		return stageState, openError(err)
	}
	key, err := openKey(ctx, c.keyFile, d.files)
	if err != nil {
		return stageState, err
	}
	app.Close = append(app.Close, func(context.Context) error { return key.Close() })
	var who *people.People
	if d.accounts != nil {
		if who, err = people.Open(ctx, people.Config{Settings: settings, DB: d.accounts, Key: key.sealer()}); err != nil {
			return stageState, err
		}
		app.Close = append(app.Close, who.Close)
	}
	marks := key.sealer()
	if marks == nil {
		marks = sealed.NewEphemeral() // for repeats and pages, until the next start
	}
	srv, err := server.New(server.Config{Store: d.store, Backups: d.backups, Data: d.data, Restart: restart, Level: c.level, Errors: c.errors, People: who, Sealer: marks, Key: key.stand.Load, KeyFile: c.keyFile, Secrets: key.sealer(), Webhooks: filepath.Join(c.dir, "webhooks"), Proxy: c.proxy, Version: version})
	if err != nil {
		return stageSetup, err
	}
	running.Store(srv)
	ports, err := settings.OpenPorts(ctx, &httpserver.PortsConfig{
		Name: "grelot", DataDir: c.dir, Addrs: c.addrs, Metrics: srv.Metrics(), Healthz: srv.Healthz(), Readyz: srv.Readyz(),
	})
	if err != nil {
		return stagePorts, err
	}
	asked, err := openCommands(socket(c.dir), d.store, who, srv, files, key.anew)
	if err != nil { // the server can do without
		slog.Error("admin.open.failed", "error", err.Error())
	}
	accessadmin.LogSetup(ctx, nil, who.Accounts(), "docker exec grelot /"+program, "https://<this machine>:29250")
	app.Drain = srv.Stop
	app.Parts = []lifecycle.Part{
		{Name: "ports", Run: func(ctx context.Context) error { return ports.Run(ctx, srv.Site()) }},
		{Name: "clock", Run: srv.Run},
		{Name: "key", Run: func(ctx context.Context) error { return key.watch(ctx, srv.LookAtFolders) }},
	}
	if asked != nil {
		app.Parts = append(app.Parts, lifecycle.Part{Name: "admin", Run: asked.run, Optional: true})
	}
	return "", nil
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
// helps: the server never puts something else in its place, and the other one works. No backup is removed while keep says so.
func openStore(ctx context.Context, c store.Config, keep func() bool) (d data, err error) {
	var open atomic.Pointer[sqlitestore.Set]
	d.data = c.Backup(open.Load)
	d.data.KeepAll = keep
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
		slog.Error("store.open.failed", "file", file, "error", err.Error(), "detail", explain(err)+" Nothing was put in its place. To begin anew: grelotd store reset "+file)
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
