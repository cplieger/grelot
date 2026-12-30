//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/signal"
	"strings"
	"syscall"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/storecmd"
	"github.com/cplieger/grelot/internal/store"
)

// storeCommand is what a person does with the store while the server is stopped. All but one of it is the library's.
func storeCommand(command string, args []string, version string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	dir, err := dataDir()
	if err != nil {
		fmt.Fprintf(stderr, "grelotd: %v\n", err)
		return storecmd.Failed
	}
	c := store.Config{Dir: dir, Version: version, Old: true}
	if command == "store" {
		b := c.Backup(func() *store.Store { return nil })
		if len(args) > 0 && args[0] == "backup" {
			b.Keep = c.Kept(ctx)
		}
		return storecmd.Run(ctx, b, args, stdout, stderr)
	}
	if len(args) != 1 || args[0] != "messages" {
		fmt.Fprintf(stderr, "grelotd: there is no command %q\n%s", strings.Join(append([]string{command}, args...), " "), usage)
		return storecmd.Usage
	}
	if err := resetMessages(ctx, c, stdout); err != nil {
		fmt.Fprintf(stderr, "grelotd: %v\n", err)
		return storecmd.Failed
	}
	return storecmd.Done
}

// resetMessages makes a backup, and only then empties the store of all talk. Its error says whether that was done.
func resetMessages(ctx context.Context, c store.Config, out io.Writer) (err error) {
	nothing := func(err error) error { return errors.New("nothing was emptied: " + explain(err)) }
	s, err := store.Open(ctx, c)
	if err != nil {
		return nothing(err)
	}
	defer func() { err = errors.Join(err, s.Close(context.WithoutCancel(ctx))) }()
	set, err := s.Now(ctx)
	if err != nil {
		return nothing(err)
	}
	set.Backups.ByHand = max(1, set.Backups.ByHand) // this one has to be there
	b := c.Backup(func() *store.Store { return s })
	b.Keep = store.Keep(set.Backups)
	backups, err := backup.New(b)
	if err != nil {
		return nothing(err)
	}
	made, err := backups.Run(ctx, backup.ByHand, "grelotd reset messages")
	if err == nil && len(made) == 0 {
		err = backup.ErrNotKept
	}
	if err != nil {
		return fmt.Errorf("no backup could be made: %w", nothing(err))
	}
	e, err := s.Empty(ctx)
	if errors.Is(err, sqlitestore.ErrUnknown) {
		return fmt.Errorf("nobody knows whether it was emptied, since the disk has failed: start the server and look. %w", err)
	}
	if err != nil {
		return nothing(err)
	}
	fmt.Fprintf(out, `Emptied: %d messages and %d names. Kept: %d pieces of work, %d documents, %d questions to the user.
Nobody has the unfinished work and the documents any more. Start the server, and every agent registers again.
All that was there before is in the backup %s, and "grelotd store restore %s" takes it back.
`, e.Messages, e.Names, e.Work, e.Documents, e.Questions, made[0].Name, made[0].Name)
	return nil
}

// explain says what a person can do about an error of the store.
func explain(err error) string {
	if errors.Is(err, backup.ErrFolderGone) {
		return "the folder for the backups is not there: mount it again. " + err.Error()
	}
	return storecmd.Explain("grelotd", err)
}
