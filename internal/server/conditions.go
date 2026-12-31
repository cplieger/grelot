//go:build linux

package server

import (
	"context"
	"slices"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
)

// The conditions of the server's own, beside those of the store and of its backups.
const (
	condNotOpen = "store_not_open"
	condPeople  = "accounts_not_open"
	condWords   = "store_words_stay"
	condClock   = "clock_failing"
	condFull    = "store_takes_nothing_new"
	condInvalid = "settings_not_taken"
	condKey     = "key_file_missing"
)

// condition is something that is wrong and lasts.
type condition struct {
	since time.Time // as far as this server knows
	code  string
	helps string
}

// helps says for each code what helps. They are all that there are.
var helps = map[string]string{
	condNotOpen:             notOpen,
	condPeople:              peopleGone,
	sqlitestore.CondDamaged: "a part of the store is damaged: stop the server, look with grelotd store check, and take the newest good backup back with grelotd store restore <name>",
	condWords:               "what was taken back can still stand in the file of the store: look for store.rewrite.failed in the log. It needs room for the file twice more",
	condClock:               "some names or messages do not end in time: look for clock.pass.failed in the log",

	condKey:     keyGone,
	condInvalid: "this version does not take a stored setting any more, so nothing is deleted or refused by it: GET /api/settings/sections says which section it is in, and saving that one puts it right",

	sqlitestore.CondUnknown:  "nobody knows whether the last save is on the disk: look at the disk, then start the server again",
	sqlitestore.CondFailing:  "nothing is saved: look whether the disk is full, or can only be read",
	condFull:                 "the store has nine tenths of its largest size, and takes nothing new: raise max_mb in the settings of the store, or delete what nobody needs",
	sqlitestore.CondFull:     "the store has reached its largest size: raise max_mb in the settings of the store",
	sqlitestore.CondNearFull: "the store has more than four fifths of its largest size. From nine tenths on it takes nothing new: raise max_mb in the settings of the store",
	sqlitestore.CondDiskLow:  "the disk of the store has little room left, for the store, a backup or an update: make room",
	sqlitestore.CondLogLong:  "the log of the store does not get shorter, as on a slow disk: start the server again if it stays so",

	backup.CondFolderGone: "the folder for the backups is not there: mount it again",
	backup.CondFailed:     "the last backup has failed: look for backup.failed in the log. The next try comes after 15 minutes",
	backup.CondLate:       "the backup of the last night is late: look for backup.failed in the log",
	backup.CondOldStay:    "a backup that is too old cannot be removed, so the folder grows: delete it by hand, or let the server write there",
}

// notOpen is what helps when there is no store to serve. It names no file, since who asks for the health does not sign in.
const notOpen = "the store is gone or cannot be read, and the server puts nothing in its place: grelotd store backups lists what can come back, and grelotd store restore <name> takes it back. Then start the server again"

// peopleGone is what helps when nobody can be let in.
const peopleGone = "the file with the account and the keys is gone or cannot be read, so nobody can call, and no name and no message ends meanwhile. Stop the server. Take it back with grelotd store restore <name>, as grelotd store backups lists it, or begin an empty one with grelotd store reset accounts. Either way you make your account anew, and a new key with the label of its machine gives the agents there back what is theirs"

// keyGone is what helps when the key file is not there.
const keyGone = "the key file of the server is gone, so no code of an authenticator app is right and no new key is made: put the file back where KEY_PATH says, and start the server again. If it is lost for good, grelotd admin new-key makes another one"

// wrong are the codes of all that is wrong now, with an error as far as it could be asked.
func (s *Server) wrong(ctx context.Context) (codes []string, err error) {
	if s.store == nil {
		return []string{condNotOpen}, nil
	}
	if s.people == nil {
		return []string{condPeople}, nil
	}
	if s.backups != nil {
		codes = s.backups.State(s.now()).Conditions
	}
	ofStore, err := s.store.Wrong(ctx)
	if full, unknown := s.store.Full(ctx); unknown == nil && full {
		codes = append(codes, condFull)
	}
	for code, is := range map[string]bool{condWords: s.words.Load(), condClock: s.faulty, condInvalid: s.set.Load().Invalid, condKey: s.keyGone} {
		if is {
			codes = append(codes, code)
		}
	}
	return append(codes, ofStore...), err
}

// notice keeps the list of what is wrong, and says in the log of each once that it has begun and once that it is over. What it
// cannot ask now is as it was.
func (s *Server) notice(ctx context.Context) error {
	codes, err := s.wrong(ctx)
	if err != nil {
		for _, code := range sqlitestore.Conditions() {
			if _, was := s.conditions[code]; was && !slices.Contains(codes, code) {
				codes = append(codes, code)
			}
		}
	}
	is := make(map[string]condition, len(codes))
	for _, code := range codes {
		c, known := s.conditions[code]
		if !known {
			c = condition{code: code, since: s.now(), helps: helps[code]}
			s.log.WarnContext(ctx, "condition.began", "code", code, "helps", c.helps)
		}
		is[code] = c
	}
	for code, c := range s.conditions {
		if _, still := is[code]; !still {
			s.log.InfoContext(ctx, "condition.ended", "code", code, "seconds", s.now().Sub(c.since).Seconds())
		}
	}
	s.conditions = is
	return err
}
