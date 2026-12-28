//go:build linux

package store

import (
	"cmp"
	"context"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// Session is where an agent speaks from: a session of a tool on a machine.
type Session struct {
	Tool    string
	ID      string
	Machine int64
}

// Details are what an agent says about itself.
type Details struct {
	Name        string
	Description string
	Paths       []string // where it works
}

// Machine returns the number of the machine with a name, a new one the first time.
func (s *Store) Machine(ctx context.Context, name string) (int64, error) {
	if !oneLine(name, 128) {
		return 0, refuse(Invalid, "a machine's name is one line of 1 to 128 characters")
	}
	return saved(ctx, s, func(ctx context.Context, w work) (int64, error) {
		if err := w.run(ctx, "insert into machines(name, created_at) values(?, ?) on conflict(name) do nothing", name, w.now); err != nil {
			return 0, err
		}
		id, _, err := one[int64](ctx, w, "select id from machines where name = ?", name)
		return id, err
	})
}

// Register makes a session known under a name. The same session is the same agent
// again, with all that waits for it. So is another session on the same machine, once
// nothing can wake the first and it was silent for [rule.SessionQuiet]. A name that
// has ended waits for its machine for [rule.NameWaits].
func (s *Store) Register(ctx context.Context, on Session, d Details) (Agent, error) {
	if err := d.check(); err != nil {
		return Agent{}, err
	}
	if !oneLine(on.Tool, 64) || !oneLine(on.ID, 256) || on.Machine == 0 {
		return Agent{}, refuse(Invalid, "a session needs its machine, its tool and a number of its own")
	}
	if d.Paths == nil {
		d.Paths = []string{}
	}
	return saved(ctx, s, func(ctx context.Context, w work) (Agent, error) {
		a, same, err := w.agentFor(ctx, on, d.Name)
		switch {
		case err != nil:
		case a.ID == 0:
			a.ID, err = w.newAgent(ctx, on, d.Name)
		default:
			err = w.comeBack(ctx, a, on, same)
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
		return held, false, refuse(Taken, "this session is @%s: `grelot set --name %s` changes that", mine.Name, name)
	}
	held, found, err := w.byName(ctx, name)
	if err != nil {
		return held, false, err
	}
	same = found && held.ID == mine.ID && held.Name == name
	if found && !same {
		err = mayTake(held, on, name, w.time())
	}
	if err == nil && known && !same {
		err = w.run(ctx, "update agents set session = null where id = ?", mine.ID)
	}
	return held, same, err
}

func (w work) bySession(ctx context.Context, on Session) (Agent, bool, error) {
	return sqlitestore.One(ctx, w, scanAgent, agentOf, on.Machine, on.Tool, on.ID)
}

// mayTake refuses a session that wants the name of held and is not its agent.
func mayTake(held Agent, on Session, name string, now time.Time) error {
	quiet := held.Heard.Add(rule.SessionQuiet)
	switch {
	case held.Name != name:
		return refuse(Taken, "@%s was the name of @%s a short while ago and still leads there: choose another name", name, held.Name)
	case held.MachineID != on.Machine && !held.Ended.IsZero():
		return refuse(Taken, "@%s belongs to an agent on another machine, which can come back until %s: choose another name", name, clock(held.Ends))
	case held.MachineID != on.Machine:
		return refuse(Taken, "@%s is an agent on another machine: choose another name", name)
	case held.Ended.IsZero() && held.Idle.IsZero():
		return refuse(Taken, "@%s is at work in another session on this machine, and can be woken there: choose another name. If that session is gone, try again in a few minutes", name)
	case held.Ended.IsZero() && now.Before(quiet):
		return refuse(Taken, "@%s was heard a moment ago in another session on this machine: choose another name. If that session is gone, the name is yours from %s on", name, clock(quiet))
	}
	return nil
}

func (w work) newAgent(ctx context.Context, on Session, name string) (int64, error) {
	if err := w.release(ctx, name); err != nil {
		return 0, err
	}
	id, _, err := one[int64](ctx, w, `insert into agents(name, description, machine, tool, session, heard_at, described_at, asleep_at, ends_at, created_at)
		values(?1, '', ?2, ?3, ?4, ?5, ?5, ?5, ?6, ?5) returning id`, name, on.Machine, on.Tool, on.ID, w.now, w.now+millis(rule.NameLasts))
	return id, err
}

// release takes a name that byName does not find from the row that still has it:
// its agent can no longer come back.
func (w work) release(ctx context.Context, name string) error {
	return w.run(ctx, "update agents set last_name = name, last_until_at = null, name = null where name = ?", name)
}

// comeBack gives an agent its session, new or as before. After its end, or where
// another session was before, nothing wakes this one yet, and what waits for it can
// wake it anew.
func (w work) comeBack(ctx context.Context, a Agent, on Session, same bool) error {
	err := w.run(ctx, `update agents set tool = ?2, session = ?3, heard_at = ?4, ends_at = ?5, ended_at = null, missed_at = null,
		asleep_at = iif(?6 and ended_at is null, asleep_at, ?4), signalled_at = iif(?6 and ended_at is null, signalled_at, null)
		where id = ?1`, a.ID, on.Tool, on.ID, w.now, w.now+millis(rule.NameLasts), same)
	if err != nil || a.Ended.IsZero() {
		return err
	}
	return w.waitsFor(ctx, a.ID)
}

// Set changes what an agent says about itself. What is empty stays, and nil paths
// do. An earlier name leads to the agent for [rule.OldNameLeads].
func (s *Store) Set(ctx context.Context, agent int64, d Details) (Agent, error) {
	if d.Name == "" && d.Description == "" && d.Paths == nil {
		return Agent{}, refuse(Invalid, "nothing to change: say a name, a description or paths")
	}
	return saved(ctx, s, func(ctx context.Context, w work) (Agent, error) {
		me, err := w.living(ctx, agent)
		if err != nil {
			return Agent{}, err
		}
		d.Name, d.Description = cmp.Or(d.Name, me.Name), cmp.Or(d.Description, me.Description)
		if err = d.check(); err == nil && d.Name != me.Name {
			err = w.rename(ctx, agent, d.Name)
		}
		if err != nil {
			return Agent{}, err
		}
		return w.describe(ctx, agent, d)
	})
}

func (w work) rename(ctx context.Context, agent int64, name string) error {
	held, found, err := w.byName(ctx, name)
	if err == nil && found && held.ID != agent {
		err = refuse(Taken, "@%s belongs to another agent: choose another name", name)
	}
	if err == nil {
		err = w.release(ctx, name)
	}
	if err != nil {
		return err
	}
	return w.run(ctx, "update agents set last_name = name, last_until_at = ?3, name = ?2 where id = ?1", agent, name, w.now+millis(rule.OldNameLeads))
}

// describe saves the description and the paths, nil for those it has.
func (w work) describe(ctx context.Context, id int64, d Details) (Agent, error) {
	if err := w.run(ctx, "update agents set description = ?, described_at = ? where id = ?", d.Description, w.now, id); err != nil {
		return Agent{}, err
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
	a, found, err := sqlitestore.One(ctx, w, scanAgent, agentFields+"where a.id = ?", id)
	switch {
	case err != nil:
		return a, err
	case !found || !a.Ended.IsZero():
		return a, ended(a)
	}
	return a, nil
}

func ended(a Agent) error {
	if a.Name == "" {
		return refuse(NoName, "this session has no name yet: `grelot register <name> --desc \"<what you do>\" --paths <path>,...`")
	}
	return refuse(NoName, "the name @%s ended at %s, after %d hours without a sign of you: `grelot register %s` brings it back until %s",
		a.Name, clock(a.Ended), int(rule.NameLasts.Hours()), a.Name, clock(a.Ends))
}

func (d *Details) check() error {
	switch {
	case !rule.ValidName(d.Name):
		return refuse(Invalid, "%q cannot be a name: take 2 to 48 small letters, digits and dashes, such as <repository>-<what you do>. user, all, here, everyone and mine are taken", d.Name)
	case !oneLine(d.Description, rule.MaxDescription):
		return refuse(Invalid, "say what you do in one line of 1 to %d characters", rule.MaxDescription)
	}
	for _, p := range d.Paths {
		if err := checkPath(p); err != nil {
			return err
		}
	}
	return nil
}

// oneLine reports whether s is a text of 1 to most characters without a control
// character.
func oneLine(s string, most int) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= most && !strings.ContainsFunc(s, unicode.IsControl)
}

func clock(t time.Time) string { return t.Format("2006-01-02 15:04 UTC") }

const agentOf = agentFields + "where a.machine = ? and a.tool = ? and a.session = ?"
