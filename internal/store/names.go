//go:build linux

package store

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// Session is where an agent speaks from: a session of a tool on a machine.
type Session struct {
	Tool    string
	ID      string
	Machine int64
}

// Details are what an agent says about itself. What is empty stays as it was, and nil
// paths do.
type Details struct {
	Name        string
	Description string
	// Environment is where it runs on its machine, by a text that is the same for
	// everybody there.
	Environment string
	System      string  // which one its machine has, as windows
	Paths       []Place // where it works
}

// Machine returns the number of the machine that has a key. It is called what its key is called. A key that comes for the first time
// takes over the machine of its name whose own key is gone, with all agents there: the one that was heard last, of several. Capitals
// make no other name. keys are those that there are now, and a machine that came with a backup from another server has none. Else it
// is a new machine.
func (s *Store) Machine(ctx context.Context, key, name string, keys func(context.Context) ([]string, error)) (int64, error) {
	if err := oneLine("machine", name, 128); err != nil {
		return 0, err
	}
	known := func(ctx context.Context, w work) (int64, error) {
		id, _, err := one[int64](ctx, w, "select id from machines where key = ? and name = ?", key, name)
		return id, err
	}
	if id, err := seen(ctx, s, known); id != 0 || err != nil {
		return id, err
	}
	there, err := keys(ctx)
	if err != nil {
		return 0, err
	}
	return saved(ctx, s, func(ctx context.Context, w work) (int64, error) {
		err := w.run(ctx, "update machines set name = ? where key = ?", name, key)
		if err == nil {
			err = w.takesOver(ctx, key, name, there)
		}
		err = w.runIf(ctx, err, "insert into machines(name, key, created_at) values(?, ?, ?) on conflict(key) do nothing", name, key, w.now)
		if err != nil {
			return 0, err
		}
		return known(ctx, w)
	})
}

// HadPeople says that somebody had an account here: only the person makes a key, and only with a key a machine comes. When nobody
// can read that, somebody had.
func (s *Store) HadPeople(ctx context.Context) bool {
	had, err := seen(ctx, s, func(ctx context.Context, w work) (bool, error) {
		is, _, err := one[bool](ctx, w, "select exists(select 1 from machines)")
		return is, err
	})
	return had || err != nil
}

// takesOver gives the machine of a name to a key that came for the first time.
func (w work) takesOver(ctx context.Context, key, name string, there []string) error {
	type machine struct {
		id        int64
		name, key string
	}
	all, err := sqlitestore.All(ctx, w.Tx, func(r *sql.Rows) (m machine, err error) { return m, r.Scan(&m.id, &m.name, &m.key) },
		"select id, name, coalesce(key, '') from machines m order by (select max(heard_at) from agents where machine = m.id) desc nulls last, id desc")
	if err != nil || slices.ContainsFunc(all, func(m machine) bool { return m.key == key }) {
		return err
	}
	i := slices.IndexFunc(all, func(m machine) bool { return strings.EqualFold(m.name, name) && !slices.Contains(there, m.key) })
	if i < 0 {
		return nil
	}
	return w.run(ctx, "update machines set key = ?, name = ? where id = ?", key, name, all[i].id)
}

// Behind is the agent that a session of the machine with this key is, nobody when it is none. Looking is no sign of life. In the
// middle of a save tx is that one, else nil.
func (s *Store) Behind(ctx context.Context, tx *sqlitestore.Tx, key string, on Session) (Agent, error) {
	look := func(ctx context.Context, w work) (Agent, error) {
		id, found, err := one[int64](ctx, w, "select id from machines where key = ?", key)
		if err != nil || !found {
			return Agent{}, err
		}
		on.Machine = id
		a, _, err := w.bySession(ctx, on)
		return a, err
	}
	if tx != nil {
		return look(ctx, s.work(tx))
	}
	return seen(ctx, s, look)
}

// nowhere is an agent that no session is any more, from the time ?1 on until one on its machine registers under its name.
const nowhere = "session = null, environment = null, turn_ends_at = null, asleep_at = coalesce(asleep_at, ?1)"

// MoveAgent gives a name with all that belongs to it to another machine, where the next session that registers under it is its
// agent. It says who that is.
func (s *Store) MoveAgent(ctx context.Context, name string, machine int64) (Agent, error) {
	return saved(ctx, s, func(ctx context.Context, w work) (Agent, error) {
		a, found, err := w.byName(ctx, name)
		if err == nil && (!found || a.ID == rule.User) {
			err = refuse(NoAgent, Facts{Field: "name"})
		}
		if err != nil || a.MachineID == machine {
			return a, err
		}
		return a, w.run(ctx, "update agents set machine = ?2, "+nowhere+" where id = ?3", w.now, machine, a.ID)
	})
}

// Register makes a session known under a name. The same session is the same agent
// again, with all that waits for it. So is another session on the same machine, once
// nothing can wake the first and that, its last command and the start of the store
// are [rule.SessionQuiet] ago. A name that
// has ended waits for its machine for as long as the settings say.
func (s *Store) Register(ctx context.Context, on Session, d Details) (Agent, error) {
	if err := d.check(); err != nil {
		return Agent{}, err
	}
	if on.Machine == 0 || oneLine("session", on.Tool, 64) != nil || oneLine("session", on.ID, 256) != nil {
		return Agent{}, invalid("session", errcode.FieldMalformed)
	}
	return saved(ctx, s, func(ctx context.Context, w work) (Agent, error) {
		a, same, err := w.agentFor(ctx, on, d.Name)
		switch {
		case err != nil:
		case a.ID != 0:
			switch err = w.comeBack(ctx, a, on, same); {
			case !a.Ended.IsZero():
				w.happened("agents.name.came_back", "agent", a.Name, "moved", !same)
			case !same:
				w.happened("agents.name.moved", "agent", a.Name)
			}
		case d.Description == "":
			err = invalid("description", errcode.FieldRequired)
		default:
			a.ID, err = w.newAgent(ctx, on, d.Name)
			w.happened("agents.name.began", "agent", d.Name, "tool", on.Tool)
		}
		if err != nil {
			return Agent{}, err
		}
		return w.describe(ctx, a.ID, d)
	})
}

// agentFor finds the agent that a session is under a name, none for a new one. same
// says that it was this very session's before.
func (w work) agentFor(ctx context.Context, on Session, name string) (held Agent, same bool, err error) {
	mine, known, err := w.bySession(ctx, on)
	if err != nil {
		return held, false, err
	}
	if known && mine.Ended.IsZero() && mine.Name != name {
		return held, false, refuse(HasName, Facts{Name: mine.Name})
	}
	held, found, err := w.byName(ctx, name)
	if err != nil {
		return held, false, err
	}
	same = found && held.ID == mine.ID && held.Name == name
	if found && !same && !w.canTake(held, on, name) {
		err = w.taken(ctx, held, name, on.Machine)
	}
	if err == nil && known && !same {
		err = w.run(ctx, "update agents set session = null where id = ?", mine.ID)
	}
	return held, same, err
}

func (w work) bySession(ctx context.Context, on Session) (Agent, bool, error) {
	return sqlitestore.One(ctx, w, w.agent, agentOf, on.Machine, on.Tool, on.ID)
}

// canTake reports whether a session that is new on its machine is taken for held.
func (w work) canTake(held Agent, on Session, name string) bool {
	return held.Name == name && held.MachineID == on.Machine &&
		(!held.Ended.IsZero() || held.loose || !held.asleep.IsZero() && !w.time().Before(w.free(held)))
}

// free is when another session can have the name of one that nothing is there to wake:
// it has been silent for long enough then, and no turn of it counts.
func (w work) free(a Agent) time.Time {
	quiet := at(max(a.Heard.UnixMilli(), a.asleep.UnixMilli(), w.started)).Add(rule.SessionQuiet)
	if quiet.Before(a.turnEnds) {
		return a.turnEnds
	}
	return quiet
}

// taken refuses the name that leads to held to somebody on a machine.
func (w work) taken(ctx context.Context, held Agent, name string, machine int64) error {
	f := Facts{Name: held.Name, Here: held.MachineID == machine, Seen: held.Heard}
	switch {
	case held.Name != name:
		until, _, err := one[int64](ctx, w, "select until_at from names where name = ?", name)
		if err != nil {
			return err
		}
		f.Free = at(until)
	case !held.Ended.IsZero():
		return refuse(NameWaits, Facts{Here: f.Here, Until: held.Ends})
	case f.Here && !held.asleep.IsZero():
		f.Free = w.free(held)
	}
	return refuse(NameTaken, f)
}

func (w work) newAgent(ctx context.Context, on Session, name string) (int64, error) {
	id, _, err := one[int64](ctx, w, `insert into agents(name, description, machine, tool, session, heard_at, described_at, asleep_at, ends_at, created_at)
		values(?1, '', ?2, ?3, ?4, ?5, ?5, ?5, ?6, ?5) returning id`, name, on.Machine, on.Tool, on.ID, w.now, w.now+w.forNames())
	if err != nil {
		return 0, err
	}
	return id, w.leadTo(ctx, name, id)
}

// leadTo makes a name the one of an agent. Whoever had it before no longer has:
// byName had found them.
func (w work) leadTo(ctx context.Context, name string, agent int64) error {
	return w.run(ctx, "insert into names(name, agent) values(?, ?) on conflict(name) do update set agent = excluded.agent, until_at = null", name, agent)
}

// comeBack gives an agent its session, new or as before. After its end, or where
// another session was before, nothing wakes this one yet, and what waits for it can
// wake it anew.
func (w work) comeBack(ctx context.Context, a Agent, on Session, same bool) error {
	err := w.run(ctx, `update agents set tool = ?2, session = ?3, heard_at = ?4, ends_at = ?5, ended_at = null, missed_at = null,
		before = iif(?6, before, session), taken_at = iif(?6, taken_at, ?4), turn_ends_at = iif(?6 and ended_at is null, turn_ends_at, null),
		asleep_at = iif(?6 and ended_at is null, asleep_at, ?4), signalled_at = iif(?6 and ended_at is null, signalled_at, null)
		where id = ?1`, a.ID, on.Tool, on.ID, w.now, w.now+w.forNames(), same)
	if err == nil && !a.Ended.IsZero() {
		err = w.leadTo(ctx, a.Name, a.ID)
	}
	if err != nil || a.Ended.IsZero() {
		return err
	}
	return w.waitsFor(ctx, a.ID)
}

// Set changes what an agent says about itself. A name it had before leads to it for
// [rule.OldNameLeads].
func (s *Store) Set(ctx context.Context, agent int64, d Details) (Agent, error) {
	if d.Name == "" && d.Description == "" && d.Paths == nil {
		return Agent{}, invalid("", errcode.FieldRequired)
	}
	return saved(ctx, s, func(ctx context.Context, w work) (Agent, error) {
		me, err := w.living(ctx, agent)
		if err != nil {
			return Agent{}, err
		}
		d.Name = cmp.Or(d.Name, me.Name)
		if err = d.check(); err == nil && d.Name != me.Name {
			err = w.rename(ctx, me, d.Name)
		}
		if err != nil {
			return Agent{}, err
		}
		return w.describe(ctx, agent, d)
	})
}

func (w work) rename(ctx context.Context, me Agent, name string) error {
	held, found, err := w.byName(ctx, name)
	if err == nil && found && held.ID != me.ID {
		err = w.taken(ctx, held, name, me.MachineID)
	}
	if err == nil {
		err = w.run(ctx, "update names set until_at = ? where agent = ? and until_at is null", w.now+millis(rule.OldNameLeads), me.ID)
	}
	if err == nil {
		err = w.leadTo(ctx, name, me.ID)
	}
	if err != nil {
		return err
	}
	w.happened("agents.name.changed", "agent", name, "was", me.Name)
	return w.run(ctx, "update agents set name = ? where id = ?", name, me.ID)
}

// describe saves the description, the environment and the paths, where the agent says
// them.
func (w work) describe(ctx context.Context, id int64, d Details) (Agent, error) {
	if d.Description != "" {
		if err := w.run(ctx, "update agents set description = ?, described_at = ? where id = ?", d.Description, w.now, id); err != nil {
			return Agent{}, err
		}
	}
	if d.Environment != "" || d.System != "" {
		if err := w.run(ctx, "update agents set environment = coalesce(?2, environment), system = coalesce(?3, system) where id = ?1", id, orNull(d.Environment), orNull(d.System)); err != nil {
			return Agent{}, err
		}
	}
	if d.Paths != nil {
		if err := w.workAt(ctx, id, d.Paths); err != nil {
			return Agent{}, err
		}
	}
	return w.full(ctx, id)
}

// living is an agent that acts, refused when its name has ended.
func (w work) living(ctx context.Context, id int64) (Agent, error) {
	a, found, err := sqlitestore.One(ctx, w, w.agent, agentFields+"where a.id = ?", id)
	switch {
	case err != nil:
		return a, err
	case !found || !a.Ended.IsZero():
		return a, w.ended(a)
	}
	return a, nil
}

// ended refuses one that acts and has no name, or not any more.
func (w work) ended(a Agent) error {
	f := Facts{Name: a.Name, Ended: a.Ended}
	if !a.gone(w.time()) {
		f.Until = a.Ends
	}
	return refuse(NotRegistered, f)
}

func (d *Details) check() error {
	if !rule.ValidName(d.Name) {
		return invalid("name", errcode.FieldMalformed)
	}
	if d.Description != "" {
		if err := oneLine("description", d.Description, rule.MaxDescription); err != nil {
			return err
		}
	}
	for field, s := range map[string]string{"environment": d.Environment, "system": d.System} {
		if s == "" {
			continue
		}
		if err := oneLine(field, s, 64); err != nil {
			return err
		}
	}
	for i, p := range d.Paths {
		if err := p.check(fmt.Sprintf("paths[%d]", i)); err != nil {
			return err
		}
	}
	return nil
}

// oneLine refuses all but a text of 1 to most characters without a control
// character.
func oneLine(field, s string, most int) error {
	switch {
	case strings.TrimSpace(s) == "":
		return invalid(field, errcode.FieldRequired)
	case !utf8.ValidString(s), strings.ContainsFunc(s, unicode.IsControl):
		return invalid(field, errcode.FieldMalformed)
	case utf8.RuneCountInString(s) > most:
		return tooLong(field, most, errcode.RangeCharacters)
	}
	return nil
}

// maybeLine is the same for a sentence that may be left out.
func maybeLine(field, s string) error {
	if s == "" {
		return nil
	}
	return oneLine(field, s, rule.MaxDescription)
}

const agentOf = agentFields + "where a.machine = ? and a.tool = ? and a.session = ?"
