//go:build linux

package server

import (
	"context"
	"encoding/binary"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/access/accesswire"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/storewire"
	"github.com/cplieger/go/storewire/needsapi"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// needQuestion is a question to the person that waits for an answer.
const needQuestion = "question"

// The filters of the list.
const (
	byCode  = "code"
	byLevel = "level"
	byNew   = "new"
)

// NeedCode is what can wait for the person: a condition, or a question.
type NeedCode string

// Values are all that there are.
func (NeedCode) Values() []string { return append(codes.Names(), needQuestion) }

// Open says that there can be more in a later version.
func (NeedCode) Open() bool { return true }

// Bytes bounds one.
func (NeedCode) Bytes() (lo, hi int) { return 1, 64 }

// Status is how the server stands.
type Status struct {
	httpwire.Conditions[ConditionCode]
	LastBackupAt *time.Time `json:"last_backup_at,omitempty"`
	TimeZone     string     `json:"time_zone"`
	// DiskFreeBytes is the room on the disk of the store, left out while nobody can tell.
	DiskFreeBytes *int64 `json:"disk_free_bytes,omitempty"`
	Files         []File `json:"files"`
}

// File is how large a file of the store is.
type File struct {
	Name        string `json:"name"`
	Bytes       int64  `json:"bytes"`
	UnusedBytes int64  `json:"unused_bytes"`
	LogBytes    int64  `json:"log_bytes"`
}

// Need is something that waits for the person.
type Need struct {
	Facts health.Facts `json:"facts,omitempty"`
	// Item is the question, with its title. Both are left out for a condition.
	Item  wire.Number `json:"item,omitempty"`
	Title string      `json:"title,omitempty"`
	needsapi.Need[NeedCode]
}

// Needs are all that wait.
type Needs struct {
	At time.Time `json:"at"`
	httpwire.Counted
	httpwire.List[Need]
}

type (
	needCodes  []needsapi.Code
	needLevels []needsapi.Level
)

func (needCodes) Count() (lo, hi int)  { return 1, 32 }
func (needCodes) Set() bool            { return true }
func (needLevels) Count() (lo, hi int) { return 1, 3 }
func (needLevels) Set() bool           { return true }

type needsQuery struct {
	Code  needCodes  `json:"code,omitempty"`
	Level needLevels `json:"level,omitempty"`
	New   bool       `json:"new,omitempty"`
	Muted bool       `json:"muted,omitempty"`
	httpwire.AskCounts
	httpwire.Page
}

// takes says whether a query chooses n, by all its filters but the one named.
func (q *needsQuery) takes(n *Need, but string) bool {
	return (n.MutedAt != nil) == q.Muted && (but == byNew || n.New || !q.New) &&
		(but == byCode || len(q.Code) == 0 || slices.Contains(q.Code, needsapi.Code(n.Code))) &&
		(but == byLevel || len(q.Level) == 0 || slices.Contains(q.Level, n.Level))
}

// statusRows are the calls that say how the server stands and what waits for the person. A machine gets the same answer.
func statusRows() []httpwire.Endpoint {
	return []httpwire.Endpoint{
		{
			Name: "status.get", Method: http.MethodGet, Path: "/status", Access: anybody, Response: reflect.TypeFor[Status](),
			Summary: "Read how the server stands",
			Description: explained("Everything that is wrong now, and how large the store is.",
				"`conditions`: what is wrong, each with its `code`, since when, and what is known of it. One that nobody can judge now stays as it was, such as how full a store is whose disk is gone. status.codes.all says what each code means.",
				"`files`: the files of the store, without one that nobody can read now. `unused_bytes` is room in one that is used again.",
				"`disk_free_bytes`: the room on the disk of the store. Left out while nobody can tell.",
				"`last_backup_at`: when the last good backup was made, of the file for which that is longest ago. Left out while one has none.",
				"`time_zone`: the one that the nights are counted in, empty when the container does not say its name.",
			),
		},
		{
			Name: "status.codes.all", Method: http.MethodGet, Path: "/status/codes/all", Access: anybody, Response: reflect.TypeFor[health.Codes](),
			Summary: "List what can be wrong", Description: "Every code of a condition, with what it means, how bad it is and which facts it has.",
		},
		{
			Name: "needs.list", Method: http.MethodGet, Path: "/needs", Access: anybody, List: true, Personal: true, Owners: []*httpwire.Owner{storewire.Owner()},
			Query: reflect.TypeFor[needsQuery](), Response: reflect.TypeFor[Needs](),
			Summary: "List what waits for the person",
			Description: explained("What is wrong comes first, then the questions of agents to the person, then what can wait, and in each the oldest first.",
				"`item`, `title`: the question, for the code `question`. items.get shows it, and an answer to it takes it off the list.",
				"`new`: it came up after the person has last seen the list. In the query: only that.",
				"`muted`: in the query, what somebody has muted in place of what is not.",
				"`counts`: `code`, `level` and `new` have how many there are of each.",
			),
		},
	}
}

// newNeeds keeps what people do with the list: what is muted, and when the person has last seen it.
func (s *Server) newNeeds() (*needsapi.Needs[NeedCode], error) {
	return needsapi.New[NeedCode](needsapi.Config{
		Open: func() *sqlitestore.Set {
			if s.store == nil {
				return nil
			}
			return s.store.Files()
		},
		File: store.FileName, Entries: s.asked,
		Conditions: func(ctx context.Context) ([]health.Condition, []string, error) {
			all, _ := s.Conditions(ctx) // the round of the clock logs why, and an error here would hide them all
			return all, nil, nil
		},
		Caller: func(ctx context.Context) (person, name string) { return userName, s.whoSaves(ctx) },
		Read:   anybody, Mute: anybody,
		See: httpwire.Access{Class: httpwire.Session, Schemes: []string{accesswire.SchemeSession}, Scope: people.Use, PersonOnly: true},
	})
}

func statusBindings(s *Server) []httpwire.Binding {
	return []httpwire.Binding{httpwire.Bind("status.get", s.stands), httpwire.Bind("status.codes.all", func(context.Context, httpwire.NoParts) (health.Codes, error) { return codes, nil }), httpwire.Bind("needs.list", s.waiting)}
}

func (s *Server) stands(ctx context.Context, _ httpwire.NoParts) (out Status, err error) {
	found, _, _ := s.needs.Conditions(ctx) // without the store it has them all the same
	out.Conditions, out.Files = httpwire.ConditionsOf[ConditionCode](ctx, found), []File{}
	out.TimeZone = settingsapi.ZoneName(time.Local)
	if set := s.set.Load(); set != nil {
		out.TimeZone = settingsapi.ZoneName(set.Zone)
	}
	var names []string
	if s.store != nil {
		names = []string{store.FileName, store.PeopleName}
	}
	for _, name := range names {
		db, err := s.store.Files().DB(name)
		if err != nil {
			continue
		}
		st, err := db.State(ctx) // what it could not read is a condition, and here it is left out
		if st.Bytes > 0 {
			out.Files = append(out.Files, File{Name: name, Bytes: st.Bytes, UnusedBytes: st.FreeBytes, LogBytes: st.LogBytes})
		}
		if err == nil || st.DiskBytes > 0 {
			out.DiskFreeBytes = &st.DiskBytes
		}
	}
	if good := lastGood(s.backups.State(s.now())); !good.IsZero() {
		out.LastBackupAt = new(good.UTC())
	}
	return out, nil
}

// asked are the questions that wait for the person, as entries of the list.
func (s *Server) asked(ctx context.Context, tx *sqlitestore.Tx) (all []needsapi.Entry, err error) {
	waits, err := store.AskedOfUser(ctx, tx)
	for i := range waits {
		all = append(all, entryOf(&waits[i]))
	}
	return all, err
}

// entryOf is another one once something was said to the question, or its words have changed.
func entryOf(a *store.Asking) needsapi.Entry {
	return needsapi.Entry{Since: a.At, Up: a.Said, Code: needQuestion, ID: strconv.FormatInt(a.ID, 10), Mark: strconv.FormatInt(a.Last, 10) + "-" + strconv.FormatInt(a.Revision, 10), Level: needsapi.Decide}
}

func (s *Server) waiting(ctx context.Context, c call[none, needsQuery, none]) (out Needs, err error) {
	out.At = time.Now().UTC()
	all := s.all(ctx)
	rows, counts := []Need{}, map[string]map[string]int64{byCode: {}, byLevel: {}, byNew: {}}
	for i := range all {
		n := &all[i]
		if c.Query.takes(n, "") {
			rows = append(rows, *n)
		}
		for filter, value := range map[string]string{byCode: string(n.Code), byLevel: string(n.Level), byNew: strconv.FormatBool(n.New)} {
			if c.Query.takes(n, filter) {
				counts[filter][value]++
			}
		}
	}
	for filter, of := range counts {
		if c.Query.Counts {
			out.Count(filter, of)
		}
	}
	slices.SortFunc(rows, func(a, b Need) int { return needsapi.Compare(&a.Need, &b.Need) })
	out.List, err = pageOfNeeds(&c, rows)
	return out, err
}

// all is what waits, muted or not. When the store is in trouble this is where somebody looks: what cannot be read is left out, and the
// conditions say why.
func (s *Server) all(ctx context.Context) (all []Need) {
	conditions, _, _ := s.needs.Conditions(ctx)
	var questions []store.Asking
	if s.store != nil {
		var err error
		if questions, err = s.store.Asked(ctx); err != nil {
			s.log.WarnContext(ctx, "status.read.failed", "error_type", errorType(err))
		}
	}
	entries := make([]needsapi.Entry, 0, len(conditions)+len(questions))
	for i := range conditions {
		entries, all = append(entries, needsapi.OfCondition(&conditions[i])), append(all, Need{Facts: conditions[i].Facts})
	}
	for i := range questions {
		entries, all = append(entries, entryOf(&questions[i])), append(all, Need{Item: wire.Number(questions[i].ID), Title: questions[i].Title})
	}
	judged, err := s.needs.Judge(ctx, userName, entries)
	for i := range entries {
		if e := &entries[i]; err == nil {
			all[i].Need = judged[i]
		} else { // nobody can tell what is muted, or what the person has seen
			all[i].Need = needsapi.Need[NeedCode]{Since: moment(e.Since), Code: NeedCode(e.Code), ID: needsapi.ID(e.ID), Mark: needsapi.Mark(e.Mark), Level: e.Level, New: true}
		}
	}
	return all
}

// pageOfNeeds cuts the page out of a list that is worked out whole each time. A cursor is the place in it.
func pageOfNeeds(c *call[none, needsQuery, none], all []Need) (l httpwire.List[Need], err error) {
	pos, back, err := c.OpenCursor(nil)
	if err != nil {
		return l, err
	}
	at := 0
	if len(pos) == 4 {
		at = min(int(binary.BigEndian.Uint32(pos)), len(all))
	}
	if back {
		at = max(at-c.Limit, 0)
	}
	end := min(at+c.Limit, len(all))
	l.Items, l.Offset, l.Total = all[at:end], int64(at), int64(len(all))
	place := func(n int) []byte { return binary.BigEndian.AppendUint32(nil, uint32(n)) } //nolint:gosec // what waits for one person
	if end < len(all) {
		if l.NextCursor, err = c.SealNext(place(end)); err != nil {
			return l, err
		}
	}
	if at > 0 {
		l.PrevCursor, err = c.SealPrev(place(at))
	}
	return l, err
}
