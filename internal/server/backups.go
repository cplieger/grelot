//go:build linux

package server

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cplieger/access/accesswire"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/backupapi"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/store"
)

var (
	// inPerson is a person who has just signed in, and no key.
	inPerson = httpwire.Access{
		Class: httpwire.Session, Schemes: []string{accesswire.SchemeSession}, Scope: people.Use, PersonOnly: true, RecentAuth: httpwire.RecentFullSignIn,
	}
	// setsBackups may choose the hour of the backups, their folder and how many stay.
	setsBackups = inPerson
)

// place is where the folders lie that the backups can go to, each a mount of its own.
const place = "/backups"

// backupCalls are the calls for the backups of this server. restart ends it so that its start runs again.
func (s *Server) backupCalls(c *Config, section *settings.Section[backupapi.Settings]) (*backupapi.Calls, error) {
	return backupapi.New(backupapi.Config{
		Backups: c.Backups, Store: c.Data.Store, Open: c.Data.Open, Dir: c.Data.Dir, Place: place, Section: section, SettingsFile: store.FileName,
		Read: anybody, Make: anybody, Settings: setsBackups, Restore: inPerson, Setup: accesswire.SetupAccess(),
		Who: s.whoSaves, Restart: c.Restart, Before: s.logged, Logger: s.log,
		Zone: func() *time.Location {
			if set := s.set.Load(); set != nil {
				return set.Zone
			}
			return nil
		},
		Counts: map[string]backupapi.Table{nameItems: {File: store.FileName, Table: nameItems}, "agents": {File: store.FileName, Table: "names"}},
	})
}

// backupRow is the section with their numbers, which asks for the same.
func backupRow(calls *backupapi.Calls) settingsapi.Row {
	row := calls.Row()
	if section, ok := row.(*settingsapi.Section[backupapi.Settings, settingsapi.NoSecrets]); ok {
		section.SaveAccess, section.ReadRight = setsBackups, inPerson.Scope
	}
	return row
}

// logged writes into the security log what somebody is about to do with the backups. During the setup there is nobody, and no log
// that stays.
func (s *Server) logged(ctx context.Context, a backupapi.Act) error {
	p, signedIn := accesswire.Principal(ctx)
	if !signedIn {
		return nil
	}
	about := strings.TrimSpace(fmt.Sprintf("%s %s %s", a.Run, a.State, a.Folder))
	return s.people.Logs(ctx, p, "grelot.backups."+string(a.Does), fmt.Sprintf("%.200q", about))
}
