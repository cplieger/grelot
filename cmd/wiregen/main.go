//go:build linux

// Command wiregen writes the description of the API from its table. Run it from the
// root of the module.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/cplieger/access/accesswire"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/storewire/backupapi"
	"github.com/cplieger/go/storewire/needsapi"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/server"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// files are what it writes, below the root of the module.
var files = []string{"docs/openapi.json", "docs/api-reference.html", "docs/api-reference.md"}

func main() {
	if err := generate(context.Background(), "."); err != nil {
		fmt.Fprintln(os.Stderr, "wiregen:", err)
		os.Exit(1)
	}
}

// empty is a new server, whose accounts and backups the table asks what they offer.
func empty(ctx context.Context) (c *server.Config, end func(), err error) {
	dir, err := os.MkdirTemp("", "wiregen")
	if err != nil {
		return nil, nil, err
	}
	quiet := slog.New(slog.DiscardHandler)
	settings := people.NewSettings(quiet)
	data := store.Config{Dir: dir, Version: "none", Logger: quiet, Beside: []sqlitestore.File{settings.File()}}
	files, err := store.OpenFiles(ctx, data)
	c = &server.Config{Data: data.Backup(func() *sqlitestore.Set { return files.Set }), Restart: func() {}}
	var p *people.People
	if err == nil {
		var db *sqlitestore.DB
		if db, err = files.DB(people.FileName); err == nil {
			p, err = people.Open(ctx, people.Config{Settings: settings, DB: db, Key: sealed.NewEphemeral(), Logger: quiet})
		}
	}
	if err == nil {
		c.People = p
		c.Backups, err = backup.New(c.Data)
	}
	return c, func() {
		if p != nil {
			_ = p.Close(ctx)
		}
		if files != nil {
			_ = files.Close(ctx)
		}
		_ = os.RemoveAll(dir)
	}, err
}

func generate(ctx context.Context, root string) error {
	c, end, err := empty(ctx)
	if err != nil {
		return err
	}
	defer end()
	table, guard, err := server.Table(c)
	if err != nil {
		return err
	}
	derived, err := httpwire.Derive(table, guard.Codes)
	if err != nil {
		return err
	}
	r := wiregen.Registry{
		Table: derived,
		Enums: []wiregen.EnumRef{
			wiregen.StringEnum[wire.Ask](), wiregen.StringEnum[wire.Event](), wiregen.StringEnum[wire.Why](), wiregen.StringEnum[wire.State](), wiregen.StringEnum[wire.PartState](), wiregen.StringEnum[wire.Kind](), wiregen.StringEnum[wire.Inside](), wiregen.StringEnum[store.LogLevel](), wiregen.StringEnum[settingsapi.SecretState](), wiregen.StringEnum[settingsapi.Effect](), wiregen.StringEnum[server.ConditionCode](), wiregen.StringEnum[server.NeedCode](), wiregen.StringEnum[needsapi.Level](), wiregen.StringEnum[health.Level](), wiregen.StringEnum[health.FactKind](), wiregen.StringEnum[server.ItemSort](), wiregen.StringEnum[accesswire.LogOrder](),
			wiregen.StringEnum[backupapi.Trouble](), wiregen.StringEnum[backupapi.Outcome](), wiregen.StringEnum[backupapi.Replacer](), wiregen.StringEnum[backupapi.Refused](), wiregen.StringEnum[backupapi.Why](), wiregen.StringEnum[backupapi.Condition](),
		},
		TSNames: map[wiregen.Type]string{
			wiregen.TypeRef[health.Facts](): "ConditionFacts", wiregen.TypeRef[server.File](): "StoreFile", wiregen.TypeRef[server.Need](): "NeedRow", wiregen.TypeRef[server.Status](): "ServerStatus",
			wiregen.TypeRef[httpwire.Condition[server.ConditionCode]](): "ServerCondition", wiregen.TypeRef[needsapi.Level](): "NeedLevel",
			wiregen.TypeRef[backupapi.Change](): "BackupChange", wiregen.TypeRef[backupapi.State](): "BackupState", wiregen.TypeRef[backupapi.Why](): "BackupWhy",
		},
		OpenAPI: wiregen.OpenAPIInfo{Title: "grelot", Description: server.About},
	}
	return r.Generate(ctx, wiregen.WithOpenAPIFiles(filepath.Join(root, files[0])), wiregen.WithReferenceFiles(filepath.Join(root, files[1]), filepath.Join(root, files[2])))
}
