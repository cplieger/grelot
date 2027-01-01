//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/cplieger/access/accessadmin"
	"github.com/cplieger/go/core/envx"
	"github.com/cplieger/go/ownersock"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/server"
	"github.com/cplieger/grelot/internal/store"
)

const (
	program = "grelotd"
	// pathReset is where the running server empties itself.
	pathReset = "/reset/messages"
	// mostSaid is how much the server has to say of what it did.
	mostSaid = 64 << 10
)

// socket is where the commands of a person reach the running server.
func socket(dir string) string {
	if path := envx.String(keySocket); path != "" {
		return path
	}
	return filepath.Join(dir, "admin", "admin.sock")
}

// commands answers what a person asks for on the server itself. Only the server's own user reaches it.
type commands struct {
	ln net.Listener
	http.Server
}

func openCommands(path string, s *store.Store, who *people.People, srv *server.Server, c store.Config, newKey func(context.Context) (int, error)) (*commands, error) {
	ln, err := ownersock.Listen(ownersock.Config{Path: path})
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle(accessadmin.Path, accessadmin.Handler(accessadmin.Config{
		Program: program, Accounts: who.Accounts, SetAddress: who.SetAddress, AddProxy: who.AddProxy, ResetReach: who.ResetReach, NewKey: newKey,
	}))
	mux.HandleFunc("POST "+pathReset, func(w http.ResponseWriter, r *http.Request) {
		uid, ours := ownersock.Peer(r.Context())
		if !ours {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		said, err := emptied(r.Context(), s, c)
		if err != nil {
			slog.Warn("store.reset.failed", "peer_uid", uid, "error", err.Error())
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		srv.Emptied()
		slog.Info("store.reset.done", "peer_uid", uid)
		_, _ = io.WriteString(w, said+"Every agent registers again.\n")
	})
	return &commands{ln, http.Server{Handler: mux, ConnContext: ownersock.ConnContext, ReadHeaderTimeout: 10 * time.Second}}, nil
}

// run answers until ctx ends, and then what has begun.
func (c *commands) run(ctx context.Context) error {
	ended := make(chan error, 1)
	go func() { ended <- c.Serve(c.ln) }()
	select {
	case err := <-ended:
		return err
	case <-ctx.Done():
	}
	within, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return errors.Join(c.Shutdown(within), c.Close())
}

// askReset has the running server empty itself. running is false when there is none.
func askReset(ctx context.Context, path string) (said string, running bool, err error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+program+pathReset, http.NoBody)
	if err != nil {
		return "", false, err
	}
	resp, err := ownersock.Client(path).Do(r)
	if e, ok := errors.AsType[*ownersock.Error](err); ok && e.Code == ownersock.CodeUnavailable || errors.Is(err, ownersock.ErrPathTooLong) {
		return "", false, nil
	} else if ok {
		return "", true, errors.New(e.Hint)
	}
	if err != nil {
		return "", true, fmt.Errorf("nobody knows whether it was emptied, since the server gave no answer: look into its log. %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, mostSaid))
	if err == nil && resp.StatusCode != http.StatusOK {
		return "", true, errors.New(string(b))
	}
	return string(b), true, err
}

// adminCommand has the running server do what the library's commands ask for.
func adminCommand(args []string, stdout, stderr io.Writer) int {
	dir, err := dataDir()
	if err != nil {
		fmt.Fprintf(stderr, "grelotd: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return accessadmin.Run(ctx, accessadmin.Command{Program: program, Socket: socket(dir), Args: args, Stdout: stdout, Stderr: stderr})
}
