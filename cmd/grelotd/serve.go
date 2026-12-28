//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/sealed/v2"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/server"
	"github.com/cplieger/grelot/internal/store"
)

// longest is how long a call may take to be read and answered. A watcher's lasts 55
// seconds.
const longest = 2 * time.Minute

// keyWait is how long a start waits for the server before it to let go of the key.
const keyWait = 10 * time.Second

// serve opens the store and answers calls until ctx ends or the store has to be opened
// again.
func serve(ctx context.Context, c config, version string) (err error) {
	st, err := store.Open(ctx, store.Config{Dir: c.dir, Version: version})
	if err != nil {
		return openError(err)
	}
	defer func() { err = errors.Join(err, st.Close(context.WithoutCancel(ctx))) }()
	key, err := openKey(ctx, filepath.Join(c.dir, "key", "key"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, key.Close()) }()
	srv, err := server.New(server.Config{Store: st, Key: c.key, Sealer: key.Sealer(), Version: version})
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
	calls.ReadTimeout, calls.WriteTimeout = longest, longest
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	clockwork := make(chan error, 1)
	go func() {
		defer stop() // nobody is served without it
		clockwork <- srv.Run(ctx)
	}()
	ready.Store(true)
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

// openError says what to do about a store that does not open.
func openError(err error) error {
	for _, known := range []struct {
		is   error
		says string
	}{
		{sqlitestore.ErrLocked, "another grelot server has this folder open: stop it first, or give this one a folder of its own"},
		{sqlitestore.ErrNetworkFolder, "the folder is on a network, where the store does not work: give it one on a disk of this machine"},
		{sqlitestore.ErrMissing, "the store is gone, and something is left of it: put the file or the disk back, or empty the folder to begin anew"},
		{sqlitestore.ErrNewer, "a newer grelot has written the store: start that version"},
		{sqlitestore.ErrForeign, "somebody has changed this backup: put another one back"},
	} {
		if errors.Is(err, known.is) {
			return fmt.Errorf("%s (%w)", known.says, err)
		}
	}
	return err
}
