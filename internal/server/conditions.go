//go:build linux

package server

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/access/accesswire"
	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/settingsapi"
)

// ConditionCode names something that is wrong and lasts.
type ConditionCode string

// Values are all that there are.
func (ConditionCode) Values() []string { return codes.Names() }

// Open says that there can be more in a later version.
func (ConditionCode) Open() bool { return true }

// Bytes bounds one.
func (ConditionCode) Bytes() (lo, hi int) { return 1, 64 }

// The conditions of the server's own, beside those of the libraries.
const (
	condNotOpen       = "store_not_open"
	condPeople        = "accounts_not_open"
	condWords         = "store_words_stay"
	condClock         = "clock_failing"
	condFull          = "store_takes_nothing_new"
	condReach         = "data_reach_wide"
	condConnectionKey = "connection_key_missing"
)

var codes = slices.Concat(health.Codes{
	{Name: condNotOpen, Level: health.LevelProblem, Urgent: true, Meaning: "The store is gone or cannot be read, and nothing was put in its place."},
	{Name: condPeople, Level: health.LevelProblem, Urgent: true, Meaning: "The file with the account and the keys is gone or cannot be read, so nobody can call, and nothing ends meanwhile."},
	{Name: condClock, Level: health.LevelProblem, Urgent: true, Meaning: "For three minutes no round of the clock has done all that was due, so some names or messages do not end in time."},
	{Name: condFull, Level: health.LevelProblem, Urgent: true, Meaning: "The store has nine tenths of its largest size, and takes nothing new."},
	{Name: condWords, Level: health.LevelWarning, Meaning: "The words of a message that was taken back are still in the file of the store."},
	{Name: condConnectionKey, Subject: ofConnection, Level: health.LevelProblem, Meaning: "A connection has no key that the server can read, as after a backup came back, so its agents are not woken by the server."},
	{Name: condConnectionRefused, Subject: ofConnection, Level: health.LevelProblem, Meaning: "A tool refuses the key of its connection, so its agents are not woken by the server.", Facts: []health.FactSpec{
		{Name: labelState, Kind: health.FactText, Meaning: "credential_wait while the key is tried again later, credential_disabled once it waits for a person."},
		{Name: "status", Kind: health.FactText, Meaning: "What the tool answered."},
	}},
	{Name: condConnectionFailing, Subject: ofConnection, Level: health.LevelProblem, Meaning: "A tool has taken no wake for an agent for two minutes, or takes none at all.", Facts: []health.FactSpec{
		{Name: labelReason, Kind: health.FactText, Meaning: "What stands in the way, in a fixed word."},
	}},
	{Name: condTemplate, Subject: "connection_file", Level: health.LevelProblem, Meaning: "A file that says how to reach a tool cannot be used, and nothing is sent by it.", Facts: []health.FactSpec{
		{Name: labelReason, Kind: health.FactText, Meaning: "What is wrong with it, in a fixed word."},
		{Name: "place", Kind: health.FactText, Meaning: "Where in the file, empty for all of it."},
	}},
	health.KeyFileMissing(), health.KeyFileForeign(), health.KeyFileOlder(), health.KeyFileUnusable(), health.KeyFileGone(), health.DataReachWide(),
}, sqlitestore.ConditionCodes(), backup.ConditionCodes(), settings.ConditionCodes(), settingsapi.ConditionCodes(), httpserver.ConditionCodes(), accesswire.ConditionCodes())

// helps says for each code what helps. They are all that there are.
var helps = map[string]string{
	condNotOpen:             notOpen,
	condPeople:              peopleGone,
	sqlitestore.CondDamaged: "a part of the store is damaged: stop the server, look with grelotd store check, and take the newest good backup back with grelotd store restore <name>",
	condWords:               "what was taken back can still stand in the file of the store: look for store.rewrite.failed in the log. It needs room for the file twice more",
	condClock:               "some names or messages do not end in time: look for clock.pass.failed in the log",

	"key_file_missing":  "the key file of the server is gone, so no code of an authenticator app is right and no new key is made: put the file back where KEY_PATH says, and start the server again. If it is lost for good, grelotd admin new-key makes another one",
	"key_file_foreign":  "the key file belongs to another server, so no code of an authenticator app is right: put the right file where KEY_PATH says, and start the server again. If that is lost for good, move this one away, start the server again, and then grelotd admin new-key makes another one",
	"key_file_older":    "the key file is a copy from before the key was changed, so no code of an authenticator app is right: put the later file where KEY_PATH says, and start the server again. If that is lost for good, grelotd admin new-key goes on with this one, from the next start on",
	"key_file_unusable": "the key file is there and no key can be read from it, so no code of an authenticator app is right. If it is damaged, put the right file back from your copy. If it or its folder belongs to another user, give both to the user of the server. If the server has no access, let that user read the file and write in its folder. Then start the server again",
	"key_file_gone":     "the key file has gone while the server runs, and the server still has the key. Put the file back from your copy before the server stops, and do not start it again before that: without the file nobody can sign in with an authenticator app then",

	settings.CondInvalid: "this version does not take a stored setting any more, so nothing is deleted or refused by it. The id is its section, which GET /api/settings/sections has, or GET /api/signin/sections for reach, address, stay and factors: saving it puts it right",

	sqlitestore.CondLost:     "the data that was here is gone, the store is empty, and nobody has chosen yet: take a backup back with grelotd store restore <name>, as grelotd store backups lists it, or make your account to begin with nothing. No backup is made until then",
	sqlitestore.CondGone:     "the store is no longer in its place, so nothing is saved: bring its disk or its folder back, and do not start the server again before that. If it is lost, stop the server and take a backup back with grelotd store restore <name>",
	sqlitestore.CondUnknown:  "nobody knows whether the last save is on the disk: look at the disk, then start the server again",
	sqlitestore.CondFailing:  "nothing is saved, and agents can still read: look whether the disk is full, or can only be read. It goes on by itself, so the server needs no start",
	condFull:                 "the store has nine tenths of its largest size, and takes nothing new: raise max_mb in the settings of the store, or delete what nobody needs",
	sqlitestore.CondFull:     "the store has reached its largest size: raise max_mb in the settings of the store",
	sqlitestore.CondNearFull: "the store has more than four fifths of its largest size. From nine tenths on it takes nothing new: raise max_mb in the settings of the store",
	sqlitestore.CondDiskLow:  "the disk of the store has little room left, for the store, a backup or an update: make room",
	sqlitestore.CondLogLong:  "the log of the store does not get shorter, as on a slow disk: start the server again if it stays so",

	backup.CondFolderGone: "the folder for the backups is not there: mount it again",
	backup.CondFailed:     "the last backup has failed: look for backup.failed in the log. One of the night is tried again after 15 minutes. After one that somebody asked for, the next good backup ends this",
	backup.CondLate:       "the backup of the last night is late: look for backup.failed in the log",
	backup.CondOldStay:    "a backup that is too old cannot be removed, so the folder grows: delete it by hand, or let the server write there",

	settingsapi.CondUnconfirmed: "nobody has seen the settings that came with a restore or lie beside older data, so nothing ends and no backup is removed: read GET /api/settings/sections and the sections it names, put them right, and send its tag to POST /api/settings/confirm",
	condConnectionKey:           "a connection has no key that the server can read, as after a backup came back, since no backup has one: save it again with its address and its key",
	condConnectionRefused:       "a tool refuses the key of its connection: save the connection with the right key, or test it once the tool takes the key again",
	condConnectionFailing:       "a tool takes no wakes, and its agents need a watcher meanwhile: look whether it runs and whether the server reaches it, and test the connection. When its file leads to another server than before, save the connection again",
	condTemplate:                "a file in the folder webhooks cannot be used, so nothing is sent by it: put it right by its reason and its place, or take it away",
	condReach:                   "others than the server can read the folder: look at its mode and its access list, or mute this if you want it so",

	"login_service_silent":    "the login service has said nothing about somebody for three days, who is signed out after a week: look whether it runs and answers",
	"login_service_not_asked": "the login service does not let the server ask whether people are still there: allow it the scope offline_access",

	"tls_root_expiring":            "the root certificate of the server ends in some months: when it has made the next one, give each machine tls-public/bundle.pem from the data folder once more",
	"tls_reissue_failed":           "the server cannot renew its own certificate: look whether the disk is full or the folder tls can be written",
	"tls_leaf_file_unwritten":      "the certificate of the server is in use and not on the disk: look whether the disk is full or the folder tls can be written",
	"tls_candidate_root_invalid":   "the certificate that was to follow the own one cannot be read: remove tls/root.candidate.pem from the data folder",
	"tls_files_failing":            "the certificate from outside cannot be used: look at both files. The last good one stays until it runs out",
	"tls_files_expiring":           "nobody has renewed the certificate from outside: renew it, or take it out of the settings",
	"trusted_proxies_refused":      "an entry of the trusted proxies is no address and no network: put it right in the settings",
	"trusted_proxies_unverifiable": "the routes of this machine cannot be read, so no network of proxies is trusted: name each proxy by its address",
	"host_list_refused":            "a name of the server is no https address: put it right in the settings",
	"host_list_empty":              "no name that the server was given can be used, so it can be reached by its number alone: grelotd admin set-address https://<name>:29250",
	"host_setting_refused":         "a name for monitoring is no host name and no number: put it right in the settings",
}

// detail is that as a sentence, for the log.
func detail(code string) string {
	s := helps[code]
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

// notOpen is what helps when there is no store to serve. It names no file, since who asks for the health does not sign in.
const notOpen = "the store is gone or cannot be read, and the server puts nothing in its place: grelotd store backups lists what can come back, and grelotd store restore <name> takes it back. Then start the server again"

// peopleGone is what helps when nobody can be let in.
const peopleGone = "the file with the account and the keys is gone or cannot be read, so nobody can call, and no name and no message ends meanwhile. Stop the server. Take it back with grelotd store restore <name>, as grelotd store backups lists it, or begin an empty one with grelotd store reset accounts. Either way you make your account anew, and a new key with the label of its machine gives the agents there back what is theirs"

// found is since when this start of the server knows each condition.
type found struct {
	mu    sync.Mutex
	since map[subject]time.Time
}

type subject struct{ code, id string }

// all gives each condition the time since which it is known, where nobody has said one.
func (f *found) all(now time.Time, all []health.Condition) []health.Condition {
	f.mu.Lock()
	defer f.mu.Unlock()
	is := make(map[subject]time.Time, len(all))
	for i := range all {
		c, of := &all[i], subject{all[i].Code, all[i].ID}
		if is[of] = c.Since; c.Since.IsZero() {
			is[of] = now
			if since, was := f.since[of]; was {
				is[of] = since
			}
		}
		c.Since = is[of].UTC().Truncate(time.Second)
	}
	f.since = is
	return all
}

// condition is one of our own.
func condition(code string) health.Condition {
	i := slices.IndexFunc(codes, func(c health.Code) bool { return c.Name == code })
	return health.Condition{Code: code, Level: codes[i].Level}
}

// Conditions are all that is wrong now: for the status, for what waits for the person, for the numbers and for the log. What nobody
// can tell now is among them as it was, and err says why nobody can.
func (s *Server) Conditions(ctx context.Context) (all []health.Condition, err error) {
	var unasked []string
	if c := s.key(); c != nil {
		all = append(all, *c)
	}
	if s.store == nil {
		all = append(all, condition(condNotOpen))
	} else {
		var its []health.Condition
		its, unasked, err = s.ofStore(ctx)
		all = append(all, its...)
	}
	if s.backups != nil && s.store != nil {
		all = append(all, s.backups.State(s.now()).Conditions...)
	}
	if s.people != nil {
		its, unread, failed := s.people.Conditions(ctx)
		all, unasked, err = slices.Concat(all, s.people.OfPorts(), its), append(unasked, unread...), errors.Join(err, failed)
	}
	all = slices.Concat(all, s.templates.conditions(), s.reaches())
	return s.found.all(s.now(), s.known.Fill(all, unasked...)), err
}

// ofStore are those of a store that is open. unasked are the codes of which nobody can tell.
func (s *Server) ofStore(ctx context.Context) (all []health.Condition, unasked []string, err error) {
	all, unasked, err = s.store.Conditions(ctx)
	its, _, failed := s.ofConnections(ctx)
	if all, err = append(all, its...), errors.Join(err, failed); failed != nil {
		unasked = append(unasked, condConnectionKey)
	}
	full, unknown := s.store.Full(ctx)
	if unknown != nil {
		unasked = append(unasked, condFull)
	}
	for _, x := range []struct {
		code string
		is   bool
	}{
		{condPeople, s.people == nil || s.unread.Load()},
		{condFull, unknown == nil && full},
		{condWords, s.words.Load()},
		{condClock, s.people != nil && s.late()},
	} {
		if x.is {
			c := condition(x.code)
			c.Unhealthy = x.code == condPeople
			all = append(all, c)
		}
	}
	return all, unasked, err
}

// lastGood is when the last good backup was made, of the file for which that is longest ago, and zero while one has none.
func lastGood(st backup.State) (good time.Time) {
	for _, f := range st.Files {
		if f.LastGood.IsZero() {
			return time.Time{}
		}
		if good.IsZero() || f.LastGood.Before(good) {
			good = f.LastGood
		}
	}
	return good
}

// LookAtFolders notes who else can read the folders that are for the server alone. A disk that hangs holds it up, and nothing else.
func (s *Server) LookAtFolders() {
	of := map[string]*filesafe.Reach{}
	for id, dir := range s.private {
		if reach, err := filesafe.CheckDataDir(dir); err == nil {
			of[id] = reach
		}
	}
	s.readers.Store(&of)
}

// reaches says who else can read the data, by the last look. It refuses nothing: whether that is right is for the person to say, and to
// mute.
func (s *Server) reaches() (all []health.Condition) {
	of := maps.Clone(*s.readers.Load())
	if s.backups != nil {
		of["data_dir:backups"] = s.backups.State(s.now()).Reach
	}
	for _, id := range slices.Sorted(maps.Keys(of)) {
		if of[id] == nil {
			continue
		}
		c := health.Condition{Code: condReach, ID: id, Level: health.LevelWarning}
		c.Facts.SetText("path_kind", "directory")
		c.Facts.SetText("grant", grant(of[id]))
		all = append(all, c)
	}
	return all
}

// grant is the widest of a reach, in the words of [health.DataReachWide].
func grant(r *filesafe.Reach) health.Text {
	const mode, list = filesafe.PrincipalGroupBits | filesafe.PrincipalOtherBits, filesafe.PrincipalNamedUser | filesafe.PrincipalNamedGroup | filesafe.PrincipalOwningGroup | filesafe.PrincipalEveryone
	has := func(c filesafe.PrincipalClass) bool { return r.Principals&c != 0 }
	switch {
	case r.Kind == filesafe.ReachUnproven, has(mode) && has(list):
		return "unproven"
	case has(filesafe.PrincipalEveryone):
		return "acl_everyone"
	case has(filesafe.PrincipalNamedGroup | filesafe.PrincipalOwningGroup):
		return "acl_group"
	case has(filesafe.PrincipalNamedUser):
		return "acl_user"
	case has(filesafe.PrincipalOtherBits):
		return "other"
	}
	return "group"
}

// notice says in the log what has begun, what has changed and what is over since the last round, and [Server.Healthz] goes by it. That the
// store has gone is no trouble before the second round: it can be a blink.
func (s *Server) notice(ctx context.Context) error {
	all, err := s.Conditions(ctx)
	for i := range all {
		if c := &all[i]; c.Code == sqlitestore.CondGone && s.now().Sub(c.Since) < s.beat {
			c.Unhealthy = false
		}
	}
	s.told.Record(all)
	if err != nil && ctx.Err() == nil {
		s.log.WarnContext(ctx, "status.read.failed", "error", err.Error())
	}
	return err
}
