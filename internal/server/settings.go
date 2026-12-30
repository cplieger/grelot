//go:build linux

package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/backupapi"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// The codes that the settings answer with, beside those of the library.
const (
	codePersonOnly  errcode.Code = "person_shortens"
	codePathsStored errcode.Code = "paths_stored"
	codeFull        errcode.Code = condFull

	// What a check warns of: how much of each would end at once. It has a day more.
	codeEndsMessages errcode.Code = "ends_messages"
	codeEndsEveryone errcode.Code = "ends_messages_to_everyone"
	codeEndsWork     errcode.Code = "ends_finished_work"
	codeEndsRecord   errcode.Code = "ends_record"
	codeEndsVersions errcode.Code = "ends_versions"
	codeEndsNames    errcode.Code = "ends_names"
)

func init() {
	const day = "So many end one day after the save. Until then a longer time keeps them."
	for code, what := range map[errcode.Code]string{
		codeEndsMessages: "Messages are over by this time. ", codeEndsEveryone: "Messages to everybody are over by this time. ", codeEndsWork: "Finished work is over by this time, and keeps a line of its own. ",
		codeEndsRecord: "Lines of finished work and questions to the user are over by this time. ", codeEndsVersions: "Older versions of documents and work are over by this time. ", codeEndsNames: "Names of agents are over by this time, and their work belongs to nobody then. ",
	} {
		specs[code] = httpwire.Spec{Status: http.StatusUnprocessableEntity, NoEffect: true, Remediation: what + day}
	}
	specs[codeFull] = httpwire.Spec{Status: http.StatusInsufficientStorage, NoEffect: true, Remediation: "The store has nine tenths of the size that a person allows it, so nothing new goes in. Reading, finishing and deleting still work."}
	specs[codePersonOnly] = httpwire.Spec{Status: http.StatusUnprocessableEntity, NoEffect: true, Remediation: "Only a person can shorten this, since it deletes what is older."}
	specs[codePathsStored] = httpwire.Spec{Status: http.StatusUnprocessableEntity, NoEffect: true, Remediation: "Paths are stored that begin with this. It can be changed only while there are none."}
}

// isPerson says that the user makes a call, and no machine.
func isPerson(ctx context.Context) bool { return callerOf(ctx).as.ID == rule.User }

// whoSaves is who stands in the history.
func whoSaves(ctx context.Context) string {
	if isPerson(ctx) {
		return "user"
	}
	me := callerOf(ctx)
	if me.as.Name == "" {
		return me.machine
	}
	return "@" + me.as.Name + " on " + me.machine
}

// settingsRows are the calls of the settings. Without a server they describe themselves alone.
func settingsRows(s *Server) (*httpwire.Adapter, error) {
	sections, access := store.NewSettings(), httpwire.Access{Class: httpwire.Key, Schemes: []string{schemeKey}}
	if s != nil && s.store != nil {
		sections = s.store.Settings()
	}
	rules := &settingRules{s}
	return settingsapi.Adapter(settingsapi.Set{
		Name: "settings", Settings: sections.All, Read: access, Save: access, Who: whoSaves,
		File:   func() (*sqlitestore.DB, error) { return s.store.DB(), nil },
		Landed: func(ctx context.Context) error { return s.takeOver(ctx) },
		Rows: []settingsapi.Row{
			&settingsapi.Section[store.General, settingsapi.NoSecrets]{Section: sections.General, Title: "General"},
			&settingsapi.Section[store.Keeping, settingsapi.NoSecrets]{
				Section: sections.Keeping, Title: "How long things stay", Rule: rules.keeping,
				Codes: []errcode.Code{codePersonOnly}, Warns: []errcode.Code{codeEndsMessages, codeEndsEveryone, codeEndsWork, codeEndsRecord, codeEndsVersions, codeEndsNames},
				Saved: func(ctx context.Context, tx *sqlitestore.Tx, st settings.Stored[store.Keeping]) error {
					if len(st.Changed) == 0 {
						return nil
					}
					return s.store.Shorten(ctx, tx)
				},
			},
			&settingsapi.Section[store.Size, settingsapi.NoSecrets]{Section: sections.Size, Title: "The size of the store"},
			&settingsapi.Section[backupapi.Settings, settingsapi.NoSecrets]{Section: sections.Backups, Title: "Backups", Rule: rules.backups, Codes: []errcode.Code{codePersonOnly}, SaveAccess: access},
			&settingsapi.Section[store.Paths, settingsapi.NoSecrets]{Section: sections.Paths, Title: "Shared paths", Rule: rules.paths, Codes: []errcode.Code{codePathsStored}, Warns: []errcode.Code{codePathsStored}},
			&settingsapi.Section[store.Log, settingsapi.NoSecrets]{Section: sections.Log, Title: "Log"},
		},
	})
}

// settingRules look at what a section cannot see by itself.
type settingRules struct{ s *Server }

// shorter is a number that a person alone makes smaller. 0 is for ever where never says so, and none otherwise.
type shorter struct {
	field    string
	was, now int64
	never    bool
}

func (x shorter) judge(ctx context.Context, f *settingsapi.Findings) {
	less := x.now < x.was
	if x.never {
		less = x.now != 0 && (x.was == 0 || less)
	}
	if less && !isPerson(ctx) {
		f.Refuse(x.field, codePersonOnly, x.field)
	}
}

func (r *settingRules) keeping(ctx context.Context, q sqlitestore.Queryer, f *settingsapi.Findings, before *store.Keeping, now store.Keeping) error {
	was := r.s.store.Settings().Keeping.Default()
	if before != nil {
		was = *before
	}
	for _, x := range []shorter{
		{"message_days", was.MessageDays, now.MessageDays, false},
		{"everyone_days", was.EveryoneDays, now.EveryoneDays, false},
		{"work_days", was.WorkDays, now.WorkDays, false},
		{"record_days", was.RecordDays, now.RecordDays, true},
		{"version_days", was.VersionDays, now.VersionDays, false},
		{"name_hours", was.NameHours, now.NameHours, false},
	} {
		x.judge(ctx, f)
	}
	n, err := r.s.store.Ending(ctx, q, now.Rule(nil))
	if err != nil {
		return err
	}
	f.WarnCount(codeEndsMessages, n.Message)
	f.WarnCount(codeEndsEveryone, n.Everyone)
	f.WarnCount(codeEndsWork, n.Work)
	f.WarnCount(codeEndsRecord, n.Left)
	f.WarnCount(codeEndsVersions, n.Version)
	f.WarnCount(codeEndsNames, n.Name)
	return nil
}

func (r *settingRules) backups(ctx context.Context, _ sqlitestore.Queryer, f *settingsapi.Findings, before *backupapi.Settings, now backupapi.Settings) error {
	was := r.s.store.Settings().Backups.Default()
	if before != nil {
		was = *before
	}
	for _, x := range []shorter{{"nightly", int64(was.Nightly), int64(now.Nightly), false}, {"by_hand", int64(was.ByHand), int64(now.ByHand), false}, {"by_key", int64(was.ByKey), int64(now.ByKey), false}} {
		x.judge(ctx, f)
	}
	return nil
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
	"settings.general.save": explained(" It is one:", "`time_zone`: the name of the time zone that a day is counted in, such as `Europe/Paris`, `UTC` at first. The backup of the night and the older versions of a day go by it. The log stays in UTC."),
	"settings.keeping.save": explained(" A shorter time deletes what is older, one day after the save at the earliest, and only a person makes one shorter. The check says how much of each that is. A number that a new version does not take any more ends nothing until it is saved again. They are:",
		"`message_days`: a message goes so long after the last word in it. 1 to 365, 3 at first.",
		"`everyone_days`: the same for one that was sent to everybody. 1 to 365, 7 at first.",
		"`work_days`: finished work goes so long after the last word in it, or after somebody last opened it, and keeps one line. 1 to 365, 14 at first.",
		"`record_days`: that line goes after so long, and so do questions to the user with their words. 30 to 3650, 365 at first, and 0 is for ever.",
		"`version_days`: an older version of a document or of work goes so long after another one took its place. What the user wrote stays. 1 to 365, 30 at first.",
		"`name_hours`: the name of an agent that nothing can wake ends so long after its last sign, and nobody has its work then. 2 to 720, 24 at first.",
	),
	"settings.store.save": explained(" It is one:", "`max_mb`: how large the store may become, in MB. From 80 percent on the server warns, and from 90 percent it takes nothing new, while reading, deleting and finishing go on, and so do the words of the user. 100 to 1000000, or 0 for no limit, as at first."),
	"settings.backups.save": explained(" Only a person keeps fewer. They are:",
		"`hour`: the hour of the backup of the night, 2 at first.",
		"`nightly`, `by_hand`, `by_key`: how many of each kind stay, 7, 7 and 3 at first. 0 makes none.",
	),
	"settings.paths.save": explained(" It is one:", "`root`: the path in which all repositories lie, as every agent names it, `/workspace` at first. It can be changed while no path is stored. The program takes it from the server."),
	"settings.log.save":   explained(" It is one:", "`level`: `debug`, `info`, `warn` or `error`, `info` at first."),
}

// level has the log say as much as this.
func (s *Server) level(name string) error {
	if s.logLevel == nil {
		return nil
	}
	var l slog.Level
	err := l.UnmarshalText([]byte(name))
	if err == nil {
		s.logLevel.Set(l)
	}
	return err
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
	if s.backups != nil {
		err = s.backups.SetKeep(store.Keep(set.Backups))
	}
	return errors.Join(err, s.store.Limit(ctx, set.MaxMB), s.level(set.Level))
}
