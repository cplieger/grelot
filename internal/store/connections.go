//go:build linux

package store

import (
	"cmp"
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
)

//go:embed connections.sql
var connections string

// Connection is a tool that the server wakes itself, for its sessions on one machine.
type Connection struct {
	Changed   time.Time
	Off       time.Time // when its key was refused for good, zero while it goes
	Shown     map[string]string
	Name      string
	Template  string
	Tool      string
	Machine   string // what the key of the machine is called
	Key       string // the number of that key, empty when it is one of another server
	Server    string
	sealed    string
	mark      string
	Secrets   []string // the fields that have a secret
	ID        int64
	Revision  int64
	MachineID int64
	binding   int64
	Status    int // what the tool answered when it was off
	Active    bool
}

// Again says that its secrets have to be typed once more: it came with a backup, which has none.
func (c *Connection) Again() bool { return c.sealed == "" && len(c.Secrets) > 0 }

// Serves says whether it wakes a session.
func (c *Connection) Serves(on Session) bool { return c.Tool == on.Tool && c.MachineID == on.Machine }

// RefusedKey is the mark of the key that was refused for good, empty while none was.
func (c *Connection) RefusedKey() string { return c.mark }

// Open gives its secrets. Without the key that has sealed them it is an error.
func (c *Connection) Open(s *sealed.Sealer) (map[string]masked.Secret, error) {
	all := map[string]masked.Secret{}
	if c.sealed == "" {
		return all, nil
	}
	text, err := settings.OpenSealed(s, ofConnections, strconv.FormatInt(c.ID, 10), c.binding, c.sealed)
	if err != nil {
		return nil, err
	}
	var plain map[string]string
	err = json.Unmarshal([]byte(text.Reveal()), &plain)
	for name, v := range plain {
		all[name] = masked.NewSecret(v)
	}
	return all, err
}

// Connecting is what a person saves of a connection. Saving it lets a key that was refused go again.
type Connecting struct {
	Shown    map[string]string
	Secrets  map[string]masked.Secret // all of them
	Seal     *sealed.Sealer           // seals them
	Name     string
	Template string
	Tool     string
	Server   string
	Machine  int64
	Active   bool
}

// Connections are all of them, by name.
func (s *Store) Connections(ctx context.Context) ([]Connection, error) {
	return seen(ctx, s, func(ctx context.Context, w work) ([]Connection, error) {
		return sqlitestore.All(ctx, w, scanConnection, allConnections+"order by c.name")
	})
}

// Connection is one of them.
func (s *Store) Connection(ctx context.Context, id int64) (Connection, error) {
	return seen(ctx, s, func(ctx context.Context, w work) (Connection, error) { return w.connection(ctx, id) })
}

func (w work) connection(ctx context.Context, id int64) (Connection, error) {
	c, found, err := sqlitestore.One(ctx, w, scanConnection, allConnections+"where c.id = ?", id)
	if err == nil && !found {
		err = refuse(NoConnection, Facts{})
	}
	return c, err
}

// Connect saves a connection, a new one with the id 0. from is the revision that the person has before them.
func (s *Store) Connect(ctx context.Context, id, from int64, n *Connecting) (Connection, error) {
	return saved(ctx, s, func(ctx context.Context, w work) (c Connection, err error) {
		c, err = w.next(ctx, id, from)
		if err != nil {
			return c, err
		}
		next := c.Revision + 1
		lies, err := n.seals(c.ID, next)
		if err != nil {
			return c, err
		}
		names := slices.Sorted(maps.Keys(n.Secrets))
		if err = w.run(ctx, putConnection, c.ID, n.Name, n.Template, n.Tool, n.Machine, n.Active, n.Server, object(n.Shown), list(names), orNull(lies), next, w.now); err != nil {
			return c, twice(err)
		}
		return w.connection(ctx, c.ID)
	})
}

// next is the connection that a save changes, or the number of a new one.
func (w work) next(ctx context.Context, id, from int64) (c Connection, err error) {
	if id == 0 {
		c.ID, _, err = one[int64](ctx, w, "select coalesce((select seq from sqlite_sequence where name = 'connections'), 0) + 1")
		return c, err
	}
	if c, err = w.connection(ctx, id); err == nil && c.Revision != from {
		err = refuse(Newer, Facts{Saved: c.Changed})
	}
	return c, err
}

// seals is all the secrets in one text, empty without any.
func (n *Connecting) seals(id, binding int64) (string, error) {
	if len(n.Secrets) == 0 {
		return "", nil
	}
	plain := map[string]string{}
	for name, v := range n.Secrets {
		plain[name] = v.Reveal()
	}
	return settings.Seal(n.Seal, ofConnections, strconv.FormatInt(id, 10), binding, masked.NewSecret(object(plain)))
}

func object(of map[string]string) string {
	b, _ := json.Marshal(of) // texts alone
	return string(b)
}

// twice names the field that another connection has the same.
func twice(err error) error {
	switch of, _ := sqlitestore.Conflict(err); {
	case strings.Contains(of, "connections.tool"):
		return invalid("key", errcode.FieldDuplicate)
	case strings.Contains(of, "connections.name"):
		return invalid("name", errcode.FieldDuplicate)
	}
	return err
}

// Disconnect takes one away for good.
func (s *Store) Disconnect(ctx context.Context, id int64) error {
	return s.save(ctx, func(ctx context.Context, w work) error {
		_, err := w.connection(ctx, id)
		return w.runIf(ctx, err, "delete from connections where id = ?", id)
	})
}

// RefuseKey notes that the key of a connection was refused for good, with a mark that tells it from another key, and with an empty
// mark that it goes again. Nothing happens to one that is gone.
func (s *Store) RefuseKey(ctx context.Context, id int64, mark string, at time.Time, status int) error {
	return s.save(ctx, func(ctx context.Context, w work) error {
		if mark == "" {
			return w.run(ctx, "update connections set off_at = null, off_status = null, off_mark = null where id = ? and off_at is not null", id)
		}
		return w.run(ctx, "update connections set off_at = ?, off_status = ?, off_mark = ? where id = ?", at.UnixMilli(), status, mark, id)
	})
}

// Serving is an agent that a connection wakes.
type Serving struct {
	Name  string
	On    Session
	Agent int64
}

// Served are the agents that are there in a tool on a machine.
func (s *Store) Served(ctx context.Context, tool string, machine int64) ([]Serving, error) {
	return seen(ctx, s, func(ctx context.Context, w work) ([]Serving, error) {
		return sqlitestore.All(ctx, w, func(r *sql.Rows) (a Serving, err error) {
			a.On = Session{Tool: tool, Machine: machine}
			err = r.Scan(&a.On.ID, &a.Agent, &a.Name)
			return a, err
		}, servedBy, machine, tool)
	})
}

func scanConnection(r *sql.Rows) (c Connection, err error) {
	var off, changed maybe
	var shown, secrets []byte
	err = r.Scan(&c.ID, &c.Name, &c.Template, &c.Tool, &c.MachineID, &c.Machine, &c.Key, &c.Active, &c.Server, &shown, &secrets, &c.sealed, &c.binding, &off, &c.Status, &c.mark, &c.Revision, &changed)
	if err == nil {
		err = cmp.Or(json.Unmarshal(shown, &c.Shown), json.Unmarshal(secrets, &c.Secrets))
	}
	c.Off, c.Changed = off.Time, changed.Time
	return c, err
}

const (
	ofConnections  = "connections"
	allConnections = `select c.id, c.name, c.template, c.tool, c.machine, m.name, coalesce(m.key, ''), c.active, c.server, c.shown, c.secrets, coalesce(c.sealed, ''), c.binding,
		c.off_at, coalesce(c.off_status, 0), coalesce(c.off_mark, ''), c.revision, c.changed_at from connections c join machines m on m.id = c.machine `
	putConnection = `insert into connections(id, name, template, tool, machine, active, server, shown, secrets, sealed, binding, revision, changed_at)
		values(?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?11, ?12)
		on conflict(id) do update set name = excluded.name, template = excluded.template, tool = excluded.tool, machine = excluded.machine, active = excluded.active, server = excluded.server,
			shown = excluded.shown, secrets = excluded.secrets, sealed = excluded.sealed, binding = excluded.binding, revision = excluded.revision, changed_at = excluded.changed_at,
			off_at = null, off_status = null, off_mark = null`
	servedBy = "select session, id, name from agents where machine = ? and tool = ? and session is not null and ended_at is null"
)
