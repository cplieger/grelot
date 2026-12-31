//go:build linux

package server

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/storewire/backupapi"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// The codes that the settings answer with, beside those of the library.
const (
	codePersonOnly  errcode.Code = "person_shortens" // httpwire keeps person_required for itself, and a field cannot have it
	codePathsStored errcode.Code = "paths_stored"
	codeFull        errcode.Code = condFull

	// What a check warns of: how much of each would end at once. It has a day more.
	codeEndsMessages errcode.Code = "ends_messages"
	codeEndsEveryone errcode.Code = "ends_messages_to_everyone"
	codeEndsWork     errcode.Code = "ends_finished_work"
	codeEndsRecord   errcode.Code = "ends_record"
	codeEndsVersions errcode.Code = "ends_versions"
	codeEndsNames    errcode.Code = "ends_names"
	codeEndsWaiting  errcode.Code = "ends_names_waiting"
)

func init() {
	const day = "So many end one day after the save. Until then a longer time keeps them."
	for code, what := range map[errcode.Code]string{
		codeEndsMessages: "Messages are over by this time. ", codeEndsEveryone: "Messages to everybody are over by this time. ", codeEndsWork: "Finished work is over by this time, and keeps a line of its own. ",
		codeEndsRecord: "Lines of finished work and questions to the user are over by this time. ", codeEndsVersions: "Older versions of documents and work are over by this time. ", codeEndsNames: "Names of agents are over by this time, and their work belongs to nobody then. ",
		codeEndsWaiting: "Names that have ended are over by this time, and their agents cannot come back to them then. ",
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
		return userName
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
		Landed: func(ctx context.Context) error { return s.landed(ctx) },
		Rows: []settingsapi.Row{
			&settingsapi.Section[store.General, settingsapi.NoSecrets]{Section: sections.General, Title: "General", Saved: sectionSaved[store.General]("general", nil)},
			&settingsapi.Section[store.Keeping, settingsapi.NoSecrets]{
				Section: sections.Keeping, Title: "How long things stay", Rule: rules.keeping,
				Codes: []errcode.Code{codePersonOnly}, Warns: []errcode.Code{codeEndsMessages, codeEndsEveryone, codeEndsWork, codeEndsRecord, codeEndsVersions, codeEndsNames, codeEndsWaiting},
				Saved: sectionSaved[store.Keeping]("keeping", func(ctx context.Context, tx *sqlitestore.Tx) error { return s.store.Resettle(ctx, tx) }),
			},
			&settingsapi.Section[store.Size, settingsapi.NoSecrets]{Section: sections.Size, Title: "The size of the store", Saved: sectionSaved[store.Size]("store", nil)},
			&settingsapi.Section[backupapi.Settings, settingsapi.NoSecrets]{Section: sections.Backups, Title: "Backups", Removes: func(_, now backupapi.Settings) bool { return keepsFewer(s.set.Load().Keep, store.Keep(now, nil)) }, RemoveAction: "keep_fewer_backups", SaveAccess: access, Saved: sectionSaved[backupapi.Settings]("backups", nil)},
			&settingsapi.Section[store.Paths, settingsapi.NoSecrets]{Section: sections.Paths, Title: "Shared paths", Rule: rules.paths, Codes: []errcode.Code{codePathsStored}, Warns: []errcode.Code{codePathsStored}, Saved: sectionSaved[store.Paths]("paths", nil)},
			&settingsapi.Section[store.Log, settingsapi.NoSecrets]{Section: sections.Log, Title: "Log", Saved: sectionSaved[store.Log]("log", nil)},
		},
	})
}

// settingRules look at what a section cannot see by itself.
type settingRules struct{ s *Server }

// less refuses a smaller number to all but a person, also where the section reads as before: a number that was not taken has its first
// value there.
func less(ctx context.Context, f *settingsapi.Findings, field string, is bool) {
	if is && !isPerson(ctx) {
		f.Refuse(field, codePersonOnly)
	}
}

func (r *settingRules) keeping(ctx context.Context, q sqlitestore.Queryer, f *settingsapi.Findings, _ *store.Keeping, now store.Keeping) error {
	is := r.s.store.Settings().Rule(now)
	was, err := store.Applied(ctx, q)
	if err != nil {
		return err
	}
	less(ctx, f, "message_days", rule.Less(is.Message, was.Message))
	less(ctx, f, "everyone_days", rule.Less(is.Everyone, was.Everyone))
	less(ctx, f, "work_days", rule.Less(is.Work, was.Work))
	less(ctx, f, "record_days", rule.Less(is.Left, was.Left))
	less(ctx, f, "version_days", rule.Less(is.Version, was.Version))
	less(ctx, f, "name_hours", rule.Less(is.Name, was.Name))
	less(ctx, f, "name_waits_days", rule.Less(is.Waits, was.Waits))
	n, err := r.s.store.Ending(ctx, q, is)
	if err != nil {
		return err
	}
	f.WarnCount(codeEndsMessages, n.Message)
	f.WarnCount(codeEndsEveryone, n.Everyone)
	f.WarnCount(codeEndsWork, n.Work)
	f.WarnCount(codeEndsRecord, n.Left)
	f.WarnCount(codeEndsVersions, n.Version)
	f.WarnCount(codeEndsNames, n.Name)
	f.WarnCount(codeEndsWaiting, n.Waits)
	return nil
}

// keepsFewer says that the next run removes backups after this change, also of a kind that was off. It is the rule of
// [backupapi.Calls.Row], which comes with the calls for the backups.
func keepsFewer(before, after map[string]backup.Keep) bool {
	fewer := func(was, now int) bool { return now < was || was == backup.None && now > 0 }
	was, now := before[store.FileName], after[store.FileName]
	return fewer(was.Nightly, now.Nightly) || fewer(was.ByHand, now.ByHand) || fewer(was.ByKey, now.ByKey)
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
	"settings.keeping.save": explained(" A shorter time deletes what is older, and only a person makes one shorter. Nothing that is there ends within a day of such a save. The check says how much of each ends once that day is over. A number that a new version does not take any more ends nothing until it is saved again. They are:",
		"`message_days`: a message goes so long after the last word in it. 1 to 365, 3 at first.",
		"`everyone_days`: the same for one that was sent to everybody. 1 to 365, 7 at first.",
		"`work_days`: finished work goes so long after the last word in it, or after somebody last opened it, and keeps one line. 1 to 365, 14 at first.",
		"`record_days`: that line goes after so long, and so do questions to the user with their words. 30 to 3650, 365 at first, and 0 is for ever.",
		"`version_days`: an older version of a document or of work goes so long after another one took its place. What the user wrote stays. 1 to 365, 30 at first.",
		"`name_hours`: the name of an agent that nothing can wake ends so long after its last sign, and nobody has its work then. 2 to 720, 24 at first.",
		"`name_waits_days`: its agent can come back to it for so long, on its machine, and what was sent to it waits. 1 to 30, 3 at first.",
	),
	"settings.store.save": explained(" It is one:", "`max_mb`: how large the store may become, in MB. From 80 percent on the server warns, and from 90 percent on agents post nothing new and change no text. All else goes on, and so do the words of the user. 100 to 1000000, or 0 for no limit. 2048 at first."),
	"settings.backups.save": explained(" Only a person keeps fewer, or has a kind made again of which none was kept: the next backup removes the older ones. They are:",
		"`hour`: the hour of the backup of the night, 2 at first.",
		"`nightly`, `by_hand`, `by_key`: how many of each kind stay, 7, 7 and 3 at first. 0 makes none.",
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
	if err := l.UnmarshalText([]byte(name)); err != nil {
		l = slog.LevelInfo
		s.log.WarnContext(ctx, "settings.level.unknown", "level", name)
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
	if s.backups != nil {
		err = s.backups.SetKeep(set.Keep)
	}
	s.store.Limit(set.MaxMB)
	s.level(ctx, set.Level)
	return err
}
