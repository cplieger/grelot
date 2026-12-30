//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/grelot/internal/server"
	"github.com/cplieger/grelot/internal/store"
)

// keyWait is how long a start waits for the server before it to let go of the key.
const keyWait = 10 * time.Second

// serve opens the store and answers calls until ctx ends or the store has to be opened
// again.
func serve(ctx context.Context, c config, level *slog.LevelVar, version string) (err error) {
	st, backups, err := openStore(ctx, store.Config{Dir: c.dir, Version: version})
	if err != nil {
		return openError(err)
	}
	if st != nil {
		defer func() { err = errors.Join(err, st.Close(context.WithoutCancel(ctx))) }()
	}
	key, err := openKey(ctx, store.Config{Dir: c.dir}.KeyFile())
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, key.Close()) }()
	srv, err := server.New(server.Config{Store: st, Backups: backups, Level: level, Key: c.key, Sealer: key.Sealer(), Version: version})
	if err != nil {
		return err
	}
	var ready atomic.Bool
	ops, err := httpserver.ListenOps(ctx, httpserver.OpsConfig{
		Setting: keyOps.String(), Addr: c.ops, Metrics: srv.Metrics(), Healthz: srv.Healthz(),
		Readyz: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if !ready.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		}),
	})
	if err != nil {
		return err
	}
	ln, err := httpserver.Listen(ctx, httpserver.ListenSetting{Name: keyPlain.String(), Addr: c.plain})
	if err != nil {
		return err
	}
	calls := httpserver.New(srv.Handler(), httpserver.WithSlogErrorLog(slog.LevelWarn))
	calls.ReadTimeout, calls.WriteTimeout = server.Longest, server.Longest // a document gets more
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	clockwork := make(chan error, 1)
	go func() {
		defer stop() // nobody is served without it
		clockwork <- srv.Run(ctx)
	}()
	ready.Store(st != nil)
	slog.Info("server.started", "version", version, "addr", ln.Addr().String(), "ops_addr", ops.Addr().String())
	err = httpserver.RunWithOps(ctx, ops, httpserver.Served{Server: calls, Listener: ln, Options: []httpserver.RunOption{
		httpserver.WithPreDrain(func(context.Context) {
			ready.Store(false)
			srv.Stop()
		}),
	}})
	stop()
	return errors.Join(err, <-clockwork)
}

// openStore takes a backup back when a person has asked for that, and opens the store. It gives none when that is lost, and says
// in the log what helps: the server never puts something else in its place.
func openStore(ctx context.Context, c store.Config) (*store.Store, *backup.Backups, error) {
	var open atomic.Pointer[store.Store]
	backups, err := backup.New(c.Backup(open.Load))
	if err != nil {
		return nil, nil, err
	}
	if err = backups.CarryOut(ctx); err != nil { // nothing has changed then
		slog.Warn("store.restore.failed", "error", err.Error())
	}
	st, err := store.Open(ctx, c)
	if store.Lost(err) {
		slog.Error("store.open.failed", "error", err.Error(), "helps", explain(err)+" Nothing was put in its place. To begin anew: grelotd store reset "+store.FileName)
		return nil, backups, nil
	}
	if err != nil {
		return nil, nil, err
	}
	open.Store(st)
	switch last, asked, err := backups.Last(ctx); {
	case err != nil:
		slog.Warn("store.restore.unknown", "error", err.Error())
	case asked && last.Ended.After(st.Ran()): // the start before this one could not know of it
		slog.Info("store.restore.ended", "names", last.Names, "back", last.Back, "refused", last.Refused, "at", last.Ended)
	}
	return st, backups, nil
}

// openKey opens the server's own key, which the first start makes. It lies in a folder that is
// readable for the server alone, and is in no backup.
func openKey(ctx context.Context, file string) (*sealed.KeyFile, error) {
	ctx, cancel := context.WithTimeout(ctx, keyWait)
	defer cancel()
	key, err := sealed.OpenKeyFile(ctx, file)
	if err == nil && key.Sealer().KeyIDs().Current == "" {
		err = key.Create(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("the key in %s cannot be used: %w", filepath.Dir(file), err)
	}
	return key, nil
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
