//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/signal"
	"slices"
	"syscall"

	"github.com/cplieger/access/account"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/storecmd"
	"github.com/cplieger/grelot/internal/people"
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
	c := store.Config{Dir: dir, Version: version, Place: store.Mounts, Old: true, Beside: []sqlitestore.File{people.NewSettings(nil).File()}}
	if command == wordStore {
		b := c.Backup(func() *sqlitestore.Set { return nil })
		if len(args) > 0 && args[0] == "backup" {
			b.Keep = store.KeepAll() // old ones go in the night, where the settings and the day after a change of them count
		}
		if code := storecmd.Run(ctx, b, args, stdout, stderr); code != storecmd.Done || len(args) == 0 {
			return code
		}
		return then(ctx, c, args, stdout, stderr)
	}
	if len(args) != 1 || args[0] != "messages" {
		fmt.Fprint(stderr, noCommand+usage)
		return storecmd.Usage
	}
	if err := resetMessages(ctx, c, stdout); err != nil {
		fmt.Fprintf(stderr, "grelotd: %v\n", err)
		return storecmd.Failed
	}
	return storecmd.Done
}

// then says what a person has to do after a command that went well.
func then(ctx context.Context, c store.Config, args []string, stdout, stderr io.Writer) int {
	switch {
	case args[0] == wordReset && slices.Contains(args[1:], people.FileName):
		if err := setupCode(ctx, c, stdout); err != nil {
			fmt.Fprintf(stderr, "grelotd: the first setup needs a code now, and it could not be made: %v. Start the server and ask it: grelotd admin setup-token\n", err)
			return storecmd.Failed
		}
	case args[0] == "restore" || args[0] == "back":
		goesBy(ctx, c, stdout)
	}
	return storecmd.Done
}

// goesBy says what counts after a restore or a way back: the settings came with it, and somebody has to have seen them before anything
// ends. Where somebody has, as when the accounts alone came back, there is nothing to say.
func goesBy(ctx context.Context, c store.Config, out io.Writer) {
	const ask = "Nothing ends and no backup is removed until you have confirmed that the settings are right. Start the server, sign in, and see docs/settings.md, \"After a restore\".\n"
	k, b, confirmed, err := c.Chosen(ctx)
	if confirmed {
		return
	}
	if err != nil {
		fmt.Fprint(out, "The settings came with it, and GET /api/settings/sections of the running server has them. "+ask)
		return
	}
	left := fmt.Sprintf("%d days", k.RecordDays)
	if k.RecordDays == 0 {
		left = "for ever"
	}
	fmt.Fprintf(out, `The settings came with it. These would count now:
  messages %d days, messages to everybody %d days, finished work %d days, its line %s, older versions %d days
  names %d hours without a sign of the agent, and %d days until it can no longer come back
  backups: the newest %d of the nights, %d made by hand, %d made with a key
%s`, k.MessageDays, k.EveryoneDays, k.WorkDays, left, k.VersionDays, k.NameHours, k.NameWaits, b.Nightly, b.ByHand, b.ByKey, ask)
}

// setupCode prints the code that the first setup asks for after a reset of the accounts.
func setupCode(ctx context.Context, c store.Config, out io.Writer) error {
	settings := people.NewSettings(slog.New(slog.DiscardHandler))
	c.Beside = []sqlitestore.File{settings.File()}
	files, err := store.OpenFiles(ctx, c)
	if err != nil {
		return err
	}
	defer func() { _ = files.Close(context.WithoutCancel(ctx)) }()
	db, err := files.DB(people.FileName)
	if err != nil {
		return err
	}
	who, err := people.Open(ctx, people.Config{Settings: settings, DB: db, Key: sealed.NewEphemeral(), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		return err
	}
	defer func() { _ = who.Close(context.WithoutCancel(ctx)) }()
	code, err := who.AccountsReset(ctx, account.OutOfBand("cli"), 0)
	if err == nil {
		fmt.Fprintf(out, `Nobody can sign in any more. The name of the server, the proxies it trusts, the certificate from outside and the names for monitoring
are gone too. Start the server, and give it the name again with grelotd admin set-address https://<name>:29250. Once you have signed
in, set the others as docs/settings.md shows under "How the server is reached".
Set the server up again with this code, which works for a day:
%s
`, code.Reveal())
	}
	return err
}

// resetMessages has the running server do it, and does it here when none runs.
func resetMessages(ctx context.Context, c store.Config, out io.Writer) (err error) {
	said, running, err := askReset(ctx, socket(c.Dir))
	if !running && err == nil {
		said, err = resetHere(ctx, c)
	}
	if err == nil {
		_, _ = io.WriteString(out, said)
	}
	return err
}

func resetHere(ctx context.Context, c store.Config) (said string, err error) {
	s, err := store.Open(ctx, c)
	if err != nil {
		return "", errors.New("nothing was emptied: " + explain(err))
	}
	defer func() { err = errors.Join(err, s.Close(context.WithoutCancel(ctx))) }()
	said, err = emptied(ctx, s, c)
	return said + "Start the server, and every agent registers again.\n", err
}

// emptied makes a backup, and only then empties the store of all talk. Its error says whether that was done.
func emptied(ctx context.Context, s *store.Store, c store.Config) (string, error) {
	nothing := func(err error) error { return errors.New("nothing was emptied: " + explain(err)) }
	if s == nil {
		return "", nothing(errors.New("the store is not open"))
	}
	b := c.Backup(s.Files)
	b.Keep = store.KeepAll() // whatever the settings say, this one is made and pushes no other out
	backups, err := backup.New(b)
	if err != nil {
		return "", nothing(err)
	}
	made, err := backups.Run(ctx, backup.ByHand, "grelotd reset messages")
	if err == nil && len(made) == 0 {
		err = backup.ErrNotKept
	}
	if err != nil {
		return "", fmt.Errorf("no backup could be made: %w", nothing(err))
	}
	e, err := s.Empty(ctx)
	if errors.Is(err, sqlitestore.ErrUnknown) {
		return "", fmt.Errorf("nobody knows whether it was emptied, since the disk has failed: start the server and look. %w", err)
	}
	if err != nil {
		return "", nothing(err)
	}
	name := made[0].Name
	for _, b := range made {
		if b.File == store.FileName {
			name = b.Name
		}
	}
	return fmt.Sprintf(`Emptied: %d messages and %d names. Kept: %d pieces of work, %d documents, %d questions to the user.
All that was there before is in the backup %s, and "grelotd store restore %s" takes it back. Nobody has the unfinished work and the documents any more.
`, e.Messages, e.Names, e.Work, e.Documents, e.Questions, name, name), nil
}

// explain says what a person can do about an error of the store.
func explain(err error) string {
	if errors.Is(err, backup.ErrFolderGone) {
		return "the folder for the backups is not there: mount it again. " + err.Error()
	}
	return storecmd.Explain("grelotd", err)
}
