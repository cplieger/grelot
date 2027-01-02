//go:build linux

package server

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/cplieger/access/accesswire"
	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// The codes that the settings answer with, beside those of the library.
const (
	codePathsStored errcode.Code = "paths_stored"
	codeFull        errcode.Code = condFull
)

func init() {
	specs[codeFull] = httpwire.Spec{Status: http.StatusInsufficientStorage, NoEffect: true, Remediation: "The store has nine tenths of the size that a person allows it, so nothing new goes in. Reading, finishing and deleting still work."}
	specs[codePathsStored] = httpwire.Spec{Status: http.StatusUnprocessableEntity, NoEffect: true, Remediation: "Paths are stored that begin with this. It can be changed only while there are none."}
}

// isPerson says that the user makes a call, and no machine.
func (s *Server) isPerson(ctx context.Context) bool { return s.callerOf(ctx).as.ID == rule.User }

// whoSaves is who stands in the history.
func (s *Server) whoSaves(ctx context.Context) string {
	if s.isPerson(ctx) {
		return userName
	}
	me := s.callerOf(ctx)
	if me.as.Name == "" {
		return me.machine
	}
	return "@" + me.as.Name + " on " + me.machine
}

// settingsRows are the calls of the settings, with those for the sign-in. sections are those of the store, or new ones without it.
func settingsRows(s *Server, sections *store.Settings) (*httpwire.Adapter, error) {
	rules := &settingRules{s}
	return s.people.Rows(settingsapi.Set{
		Name: "settings", Settings: sections.All, Read: anybody, Save: anybody, Who: s.whoSaves,
		File: func() (*sqlitestore.DB, error) {
			if s.store == nil {
				return nil, sqlitestore.ErrClosed
			}
			return s.store.DB(), nil
		},
		Saving: func(ctx context.Context, tx *sqlitestore.Tx) error { s.callerIn(ctx, tx); return nil }, // for whoever asks later in it
		Landed: func(ctx context.Context) error { return s.landed(ctx) },
		May: func(ctx context.Context, right string) bool {
			p, ok := accesswire.Principal(ctx)
			return ok && p.May(right)
		},
		Rows: []settingsapi.Row{
			&settingsapi.Section[settingsapi.GeneralSettings, settingsapi.NoSecrets]{Section: sections.General, Title: "General", Saved: sectionSaved[settingsapi.GeneralSettings](s, "general", nil)},
			&settingsapi.Section[store.Keeping, settingsapi.NoSecrets]{
				Section: sections.Keeping, Title: "How long things stay", Losses: rules.loses, Effects: store.Deletes, Removes: s.shortens, RemoveAction: "keep_shorter",
				Saved: sectionSaved[store.Keeping](s, "keeping", func(ctx context.Context, tx *sqlitestore.Tx) error { return s.store.Resettle(ctx, tx) }),
			},
			&settingsapi.Section[store.Size, settingsapi.NoSecrets]{Section: sections.Size, Title: "The size of the store", Saved: sectionSaved[store.Size](s, "store", nil)},
			backupRow(s.calls),
			&settingsapi.Section[store.Paths, settingsapi.NoSecrets]{Section: sections.Paths, Title: "Shared paths", Rule: rules.paths, Codes: []errcode.Code{codePathsStored}, Warns: []errcode.Code{codePathsStored}, Saved: sectionSaved[store.Paths](s, "paths", nil)},
			&settingsapi.Section[store.Log, settingsapi.NoSecrets]{Section: sections.Log, Title: "Log", Saved: sectionSaved[store.Log](s, "log", nil)},
		},
	})
}

// settingRules look at what a section cannot see by itself.
type settingRules struct{ s *Server }

// shortens names the times that a save makes shorter, which deletes what is older.
func (s *Server) shortens(was, now store.Keeping) (fields []string) {
	sections := s.store.Settings()
	is, said := sections.Rule(now), sections.Rule(was)
	for _, t := range []struct {
		field string
		of    func(*rule.Keeping) time.Duration
	}{
		{"message_days", func(k *rule.Keeping) time.Duration { return k.Message }},
		{"everyone_days", func(k *rule.Keeping) time.Duration { return k.Everyone }},
		{"work_days", func(k *rule.Keeping) time.Duration { return k.Work }},
		{"record_days", func(k *rule.Keeping) time.Duration { return k.Left }},
		{"version_days", func(k *rule.Keeping) time.Duration { return k.Version }},
		{"name_hours", func(k *rule.Keeping) time.Duration { return k.Name }},
		{"name_waits_days", func(k *rule.Keeping) time.Duration { return k.Waits }},
	} {
		if rule.Less(t.of(&is), t.of(&said)) {
			fields = append(fields, t.field)
		}
	}
	return fields
}

// loses counts what a save ends by one of its fields.
func (r *settingRules) loses(ctx context.Context, q sqlitestore.Queryer, now store.Keeping, field string) (settingsapi.Loss, error) {
	return r.s.store.Losing(ctx, q, r.s.store.Settings().Rule(now), field)
}

func (r *settingRules) paths(ctx context.Context, q sqlitestore.Queryer, f *settingsapi.Findings, before *store.Paths, now store.Paths) error {
	was := r.s.store.Settings().Paths.Default()
	if before != nil {
		was = *before
	}
	if was.Root == now.Root {
		return nil
	}
	n, err := r.s.store.Stored(ctx, q)
	if n > 0 {
		f.Refuse("root", codePathsStored, "root")
		f.WarnCount(codePathsStored, n)
	}
	return err
}

// settingsSay is what the calls of the settings mean, beside what the library says of them.
var settingsSay = map[string]string{
	"settings.general.save": explained(" It is one:", "`time_zone`: the name of the time zone that a day is counted in, such as `Europe/Paris`. Empty, as at first, is that of the container, which is UTC without a `TZ`. The backup of the night and the older versions of a day go by it. The log stays in UTC."),
	"settings.keeping.save": explained(" A shorter time deletes what is older, and only a person makes one shorter. Nothing that is there ends within a day of such a save. The check says how much of each ends once that day is over. A number that a new version does not take any more ends nothing until it is saved again. They are:",
		"`message_days`: a message goes so long after the last word in it. 1 to 365, 3 at first.",
		"`everyone_days`: the same for one that was sent to everybody. 1 to 365, 7 at first.",
		"`work_days`: finished work goes so long after the last word in it, or after somebody last opened it, and keeps one line. 1 to 365, 14 at first.",
		"`record_days`: that line goes after so long, and so do questions to the user with their words. 30 to 3650, 365 at first, and null is for ever.",
		"`version_days`: an older version of a document or of work goes so long after another one took its place. What the user wrote stays. 1 to 365, 30 at first.",
		"`name_hours`: the name of an agent that nothing can wake ends so long after its last sign, and nobody has its work then. 2 to 720, 24 at first.",
		"`name_waits_days`: its agent can come back to it for so long, on its machine, and what was sent to it waits. 1 to 30, 3 at first.",
	),
	"settings.store.save": explained(" It is one:", "`max_mb`: how large the store may become, in MB. From 80 percent on the server warns, and from 90 percent on agents post nothing new and change no text. All else goes on, and so do the words of the user. 100 to 1000000, or null for no limit. 2048 at first."),
	"settings.backups.save": explained(" Only a person who has just signed in changes them. With fewer than before, the next backup removes the older ones. They are:",
		"`hour`: the hour of the backup of the night, 2 at first.",
		"`nightly`, `by_hand`, `by_key`: how many of each kind stay, 7, 7 and 3 at first. 0 makes none, and those that are there stay.",
	),
	"settings.paths.save": explained(" It is one:", "`root`: the path in which all repositories lie, as every agent names it, `/workspace` at first. It can be changed while no path is stored. The program takes it from the server."),
	"settings.log.save":   explained(" It is one:", "`level`: `debug`, `info`, `warn` or `error`, `info` at first."),
}

// level has the log say as much as this, or as at first when this version does not know the name any more.
func (s *Server) level(ctx context.Context, name string) {
	if s.logLevel == nil {
		return
	}
	var l slog.Level
	if err := l.UnmarshalText([]byte(name)); err != nil || !slices.Contains(store.LogLevel("").Values(), name) { // that takes warn+4 too
		l = slog.LevelInfo
		s.log.WarnContext(ctx, "settings.value.refused", "setting", "log.level", "value", name)
	}
	s.logLevel.Set(l)
}

// takes refuses what would add to a store that is nearly full. The user can always say something.
func (s *Server) takes(ctx context.Context, me *caller) error {
	if set := s.set.Load(); set == nil || set.MaxMB == 0 || me.as.ID == rule.User {
		return nil
	}
	full, err := s.store.Full(ctx)
	if err == nil && full {
		err = &httpwire.Error{Code: codeFull}
	}
	return err
}

// takeOver has the server go by the settings as they are stored now.
func (s *Server) takeOver(ctx context.Context) error {
	set, err := s.store.Now(ctx)
	if err != nil {
		return err
	}
	s.set.Store(&set)
	err = s.calls.Apply(ctx)
	s.store.Limit(set.MaxMB)
	s.level(ctx, set.Level)
	return err
}
