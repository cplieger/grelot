//go:build linux

package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/access/accesswire"
	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/webhook"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/transport"
	"github.com/cplieger/grelot/internal/wire"
)

const (
	// app is the name by which a tool knows who calls it.
	app             = "grelot"
	pathConnections = "/connections"
	// fieldSession is the field of a template that the server fills in, with the session to wake.
	fieldSession = "session"
	// retargets is what only a person who has just signed in does: a stored key goes to another address.
	retargets = "secret_retarget"
	// anySession stands for the session where it makes no difference which one it is.
	anySession = "a-session"
)

type (
	// TemplateID is the name of a file that says how to reach a tool.
	TemplateID string
	// ToolName is what a tool is called, as in the header Grelot-Session.
	ToolName string
	// Typed is what a person typed into a field, which can be a secret.
	Typed struct{ httpwire.Secret }
	// TypedValues are all of them, by field.
	TypedValues map[string]Typed
)

// Bytes is its length.
func (TemplateID) Bytes() (lo, hi int) { return 1, 69 }

// Bytes is its length.
func (ToolName) Bytes() (lo, hi int) { return 1, 64 }

// Bytes is its length. An empty one is left out.
func (Typed) Bytes() (lo, hi int) { return 0, 16 << 10 }

// Connection is a tool that the server wakes itself.
type Connection struct {
	ChangedAt time.Time         `json:"changed_at"`
	OffAt     *time.Time        `json:"off_at,omitempty"`
	Values    map[string]string `json:"values"`
	Name      string            `json:"name"`
	Template  string            `json:"template"`
	Tool      string            `json:"tool"`
	Machine   string            `json:"machine"`
	Server    string            `json:"server"`
	Tag       string            `json:"tag"`
	Secrets   []string          `json:"secrets"`
	ID        wire.Number       `json:"id"`
	Key       wire.Number       `json:"key,omitempty"`
	OffStatus wire.Count        `json:"off_status,omitempty"`
	Again     bool              `json:"again,omitempty"`
	Active    bool              `json:"active"`
}

// Connections are all of them, and what else can be connected.
type Connections struct {
	Connections []Connection `json:"connections"`
	Templates   []Template   `json:"templates"`
}

// SaveConnection is what a person sends of one.
type SaveConnection struct {
	Values   TypedValues `json:"values,omitempty"`
	Name     wire.Name   `json:"name"`
	Template TemplateID  `json:"template"`
	Tool     ToolName    `json:"tool"`
	Key      wire.Number `json:"key"`
	Active   bool        `json:"active"`
}

// TestConnection is a connection as a person has it before them, and the agent that gets one line by it.
type TestConnection struct {
	Values     TypedValues `json:"values,omitempty"`
	Template   TemplateID  `json:"template"`
	Agent      wire.Name   `json:"agent"`
	Connection wire.Number `json:"connection,omitempty"`
	Tool       ToolName    `json:"tool"`
	Key        wire.Number `json:"key"`
}

// Tested is what came of it.
type Tested struct {
	Outcome string     `json:"outcome"`
	Reason  string     `json:"reason,omitempty"`
	Cause   string     `json:"cause,omitempty"`
	Status  wire.Count `json:"status,omitempty"`
}

// Template says what a person fills in for a tool.
type Template struct {
	ID     string          `json:"id"`
	Name   string          `json:"name"`
	Help   string          `json:"help,omitempty"`
	Link   string          `json:"link,omitempty"`
	Fields []TemplateField `json:"fields"`
	Own    bool            `json:"own,omitempty"`
}

// TemplateField is one thing of that.
type TemplateField struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	Name    string   `json:"name"`
	Help    string   `json:"help,omitempty"`
	Example string   `json:"example,omitempty"`
	Value   string   `json:"value,omitempty"`
	Choices []string `json:"choices,omitempty"`
	Needed  bool     `json:"needed,omitempty"`
}

func connectionRows() []row {
	typed := "`values`: what was typed, by the `id` of the field in connections.get. A field of the kind `address` or `secret` is stored sealed and never shown again. An empty one of these, or one that is left out, stays as it is stored. Any other field that is left out is empty afterwards."
	which := []string{
		"`template`: one of connections.get.",
		"`tool`, `key`: whose sessions it wakes: those of this tool, as agents.list names it, on the machine with this key. auth.apikeys lists the numbers of the keys. Only one connection can serve the same.",
	}
	return []row{
		answers(row{
			setsUp: true, Name: "connections.get", Method: http.MethodGet, Path: pathConnections, Summary: "Read the connections",
			Description: explained("The tools that the server wakes itself, each for its sessions on one machine, and what can be connected. That comes from files. Whoever runs the server can add some in the folder `webhooks` of its data, and one there counts in place of one of the same name.",
				"`connections`: those that there are, by name.",
				"`templates`: what can be connected. `fields` are what a person fills in, each with its `kind`: line, text, number, address, secret or choice. `value` is what it holds until somebody types something else, `needed` is true where it cannot stay empty. `own` is true for a file from that folder.",
			),
		}, (*Server).connections),
		answers(row{
			setsUp: true, Name: "connections.add", Method: http.MethodPost, Path: pathConnections + "/add", Summary: "Connect a tool",
			Description: explained("From then on the server wakes the agents that it serves, and they need no watcher.", append(which, typed, "`active`: false for one that is switched off.")...),
			Codes:       []errcode.Code{httpwire.CodeInvalidBody, codeKeyAway, webhook.CodeNotAllowed},
		}, (*Server).connect),
		answers(row{
			setsUp: true, retargets: true, Name: "connections.save", Method: http.MethodPut, Path: pathConnections + "/{id}", IfMatch: true, Summary: "Change a connection",
			Description: explained("If-Match says from which state, by its `tag`. A key that was refused goes again. Whoever changes the address and leaves the stored key as it is sends that key to another place, so they have to have signed in just before.", append(which, typed)...),
			Codes:       []errcode.Code{httpwire.CodeInvalidBody, store.NoConnection, httpwire.CodeStaleVersion, codeKeyAway, webhook.CodeNotAllowed},
		}, (*Server).saveConnection),
		answers(row{
			setsUp: true, Name: "connections.delete", Method: http.MethodDelete, Path: pathConnections + "/{id}", Summary: "Take a connection away",
			Description: "Its agents need a watcher again. What was typed is gone for good.",
			Codes:       []errcode.Code{store.NoConnection},
		}, (*Server).disconnect),
		answers(row{
			setsUp: true, retargets: true, Name: "connections.test", Method: http.MethodPost, Path: pathConnections + "/test", Summary: "Test a connection",
			Description: explained("Sends one line to the session of an agent, also before the connection is saved. Nothing is saved by it. What a tool has accepted is not yet seen: look whether the line has come.",
				append(which, typed,
					"`connection`: the one that is stored already. An address or a secret that is empty counts as it is stored there, and any other field as it is typed.",
					"`agent`: the name of an agent that it serves.",
					"`outcome`: `accepted`, `again` when the tool can take it later, or `never`. `reason` is a fixed word for what stood in the way, `cause` says it more exactly, and `status` is what the tool answered, left out without an answer.",
				)...),
			Codes: []errcode.Code{httpwire.CodeInvalidBody, store.NoConnection, codeKeyAway, webhook.CodeNotAllowed},
		}, (*Server).testConnection),
	}
}

// setsUp is who may set the server up. With a later version of access it is also a key with the right for that.
func (r *row) admitsWhoSetsUp() {
	r.Access = httpwire.Access{Class: httpwire.Session, Schemes: []string{accesswire.SchemeSession}, Scope: people.Use, PersonOnly: !r.retargets}
	if r.retargets {
		r.PersonActions = []string{retargets}
	}
}

func connectionOf(c *store.Connection) Connection {
	key, _ := strconv.ParseInt(c.Key, 10, 64)
	return Connection{
		ID: wire.Number(c.ID), Name: c.Name, Template: c.Template, Tool: c.Tool, Machine: c.Machine, Key: wire.Number(key), Server: c.Server, Values: c.Shown, Secrets: c.Secrets,
		Again: c.Again(), Active: c.Active, OffAt: moment(c.Off), OffStatus: wire.Count(c.Status), ChangedAt: c.Changed, Tag: strconv.FormatInt(c.Revision, 10),
	}
}

func (s *Server) connections(ctx context.Context, _ *caller, _ call[none, none, none]) (Connections, error) {
	all, err := s.store.Connections(ctx)
	out := Connections{Connections: make([]Connection, len(all)), Templates: s.templatesOf(ctx)}
	for i := range all {
		out.Connections[i] = connectionOf(&all[i])
	}
	return out, err
}

func (s *Server) templatesOf(ctx context.Context) []Template {
	all := s.templates.load(ctx).All()
	out := make([]Template, len(all))
	for i := range all {
		t := &all[i]
		one := Template{ID: t.ID, Name: t.Name, Help: t.Help, Link: t.Link, Own: t.Own, Fields: []TemplateField{}}
		for _, f := range t.Fields() {
			if f.ID == fieldSession {
				continue
			}
			field := TemplateField{ID: f.ID, Kind: string(f.Kind), Name: f.Name, Help: f.Help, Example: f.Example, Value: f.Value, Needed: f.Needed}
			for _, c := range f.Choices {
				field.Choices = append(field.Choices, c.Value)
			}
			one.Fields = append(one.Fields, field)
		}
		out[i] = one
	}
	return out
}

// draft is a connection as a person has it before them: what they typed over what is stored.
type draft struct {
	template webhook.Template
	values   webhook.Values // without the session
	secrets  map[string]masked.Secret
	shown    map[string]string
	server   string
	machine  machine
}

func wrongField(path string, code errcode.Code) error {
	return &httpwire.Error{Code: httpwire.CodeInvalidBody, Fields: []errcode.Field{{Path: path, Code: code}}}
}

// drafts puts together what a connection would be. was is the stored one, nil without any.
func (s *Server) drafts(ctx context.Context, was *store.Connection, id TemplateID, key wire.Number, typed TypedValues) (d draft, err error) {
	t, ok := s.templates.load(ctx).Get(string(id))
	if !ok {
		return d, wrongField("template", errcode.FieldUnknown)
	}
	if s.secrets == nil {
		return d, &httpwire.Error{Code: codeKeyAway}
	}
	stored := map[string]masked.Secret{}
	if was != nil && was.Template == t.ID {
		if stored, err = was.Open(s.secrets); err != nil && !errors.Is(err, settings.ErrDoesNotOpen) {
			return d, err
		}
	}
	d = draft{template: t, values: webhook.Values{}, secrets: map[string]masked.Secret{}, shown: map[string]string{}}
	if err = d.fill(stored, typed); err == nil {
		err = s.judges(ctx, &d)
	}
	elsewhere := was != nil && d.goesElsewhere(was, stored, typed)
	if err == nil && elsewhere {
		err = httpwire.RequirePerson(ctx, retargets)
	}
	if err == nil {
		d.machine, err = s.machineOf(ctx, key)
	}
	if err == nil && elsewhere { // before it goes there, or is saved for it
		p, _ := accesswire.Principal(ctx)
		err = s.people.Logs(ctx, p, "grelot.connections.retargeted", fmt.Sprintf("%q to %.200s", was.Name, d.server))
	}
	return d, err
}

// fill takes each field as it was typed, or else as it is stored.
func (d *draft) fill(stored map[string]masked.Secret, typed TypedValues) error {
	fields := d.template.Fields()
	for name := range typed {
		if name == fieldSession || !slices.ContainsFunc(fields, func(f webhook.Field) bool { return f.ID == name }) {
			return wrongField("values", errcode.FieldUnknown)
		}
	}
	for _, f := range fields {
		v, is := typed[f.ID]
		switch value := v.Secret.Secret; {
		case f.ID == fieldSession:
		case f.Kind.Sealed():
			if value.IsZero() {
				value = stored[f.ID]
			}
			if !value.IsZero() {
				d.values[f.ID], d.secrets[f.ID] = value, value
			}
		case is:
			d.values[f.ID], d.shown[f.ID] = value, value.Reveal()
		}
	}
	return nil
}

// judges refuses what would never be sent, also by where the name in the address leads now.
func (s *Server) judges(ctx context.Context, d *draft) error {
	values := d.with(anySession)
	if err := s.sender.Check(ctx, &d.template, values, reachOf(&d.template, values)); err != nil {
		if wrong, is := errors.AsType[errcode.FieldErrors](err); is {
			return &httpwire.Error{Code: httpwire.CodeInvalidBody, Fields: wrong}
		}
		return err
	}
	d.server = serverOf(&d.template, values)
	return nil
}

// serverOf is where a connection goes: the scheme, the host and the port. It is empty when the values do not fit the file.
func serverOf(t *webhook.Template, values webhook.Values) string {
	p, err := t.Preview(values, webhook.Message{Text: transport.TestLine})
	switch {
	case err != nil:
		return ""
	case p.Encrypted:
		return "https://" + p.Host
	}
	return "http://" + p.Host
}

// reachOf lets a connection go to its own server, wherever that is, also on this machine: whoever entered the address runs grelot. What
// hands out the keys of a cloud stays refused.
func reachOf(t *webhook.Template, values webhook.Values) webhook.Reach {
	return webhook.Reach{Home: true, Servers: []string{serverOf(t, values)}}
}

// with are the values for one session.
func (d *draft) with(session string) webhook.Values {
	return forSession(&d.template, d.values, session)
}

func forSession(t *webhook.Template, values webhook.Values, session string) webhook.Values {
	all := maps.Clone(values)
	if slices.ContainsFunc(t.Fields(), func(f webhook.Field) bool { return f.ID == fieldSession }) {
		all[fieldSession] = masked.NewSecret(session)
	}
	return all
}

func (d *draft) isAddress(id string) bool {
	return slices.ContainsFunc(d.template.Fields(), func(f webhook.Field) bool { return f.ID == id && f.Kind == webhook.KindAddress })
}

// goesElsewhere says that a stored secret would go to another address than the one it was typed for, or by a changed file to another
// server.
func (d *draft) goesElsewhere(was *store.Connection, stored map[string]masked.Secret, typed TypedValues) bool {
	moved, keeps := was.Server != d.server, false
	for id, v := range stored {
		if d.isAddress(id) {
			moved = moved || !v.Equal(d.values[id])
		} else if typed[id].IsZero() {
			keeps = true
		}
	}
	return moved && keeps
}

func (s *Server) connect(ctx context.Context, _ *caller, c call[none, none, SaveConnection]) (Connection, error) {
	return s.keeps(ctx, nil, 0, &c.Body)
}

func (s *Server) saveConnection(ctx context.Context, _ *caller, c call[wire.ItemRef, none, SaveConnection]) (Connection, error) {
	was, err := s.store.Connection(ctx, int64(c.Params.ID))
	if err != nil {
		return Connection{}, err
	}
	from, _ := strconv.ParseInt(c.IfMatch, 10, 64)
	return s.keeps(ctx, &was, from, &c.Body)
}

func (s *Server) keeps(ctx context.Context, was *store.Connection, from int64, b *SaveConnection) (Connection, error) {
	if !toolName.MatchString(string(b.Tool)) {
		return Connection{}, wrongField("tool", errcode.FieldMalformed)
	}
	if !rule.ValidName(string(b.Name)) {
		return Connection{}, wrongField("name", errcode.FieldMalformed)
	}
	d, err := s.drafts(ctx, was, b.Template, b.Key, b.Values)
	if err != nil {
		return Connection{}, err
	}
	var id int64
	if was != nil {
		id = was.ID
	}
	saved, err := s.store.Connect(ctx, id, from, &store.Connecting{
		Name: string(b.Name), Template: d.template.ID, Tool: string(b.Tool), Machine: d.machine.id, Active: b.Active, Server: d.server, Shown: d.shown, Secrets: d.secrets, Seal: s.secrets,
	})
	if err == nil {
		s.log.InfoContext(ctx, "connections.connection.saved", "connection", saved.Name, "server", saved.Server, "tool", saved.Tool, "machine", saved.Machine, "active", saved.Active)
		s.tools.look()
	}
	return connectionOf(&saved), err
}

func (s *Server) disconnect(ctx context.Context, _ *caller, c call[wire.ItemRef, none, none]) (wire.Said, error) {
	was, err := s.store.Connection(ctx, int64(c.Params.ID))
	if err == nil {
		err = s.store.Disconnect(ctx, was.ID)
	}
	if err == nil {
		s.log.InfoContext(ctx, "connections.connection.deleted", "connection", was.Name)
		s.tools.look()
	}
	return wire.Said{}, err
}

func (s *Server) testConnection(ctx context.Context, _ *caller, c call[none, none, TestConnection]) (out Tested, err error) {
	b := &c.Body
	var was *store.Connection
	if b.Connection != 0 {
		was = new(store.Connection)
		if *was, err = s.store.Connection(ctx, int64(b.Connection)); err != nil {
			return out, err
		}
	}
	d, err := s.drafts(ctx, was, b.Template, b.Key, b.Values)
	if err != nil {
		return out, err
	}
	served, err := s.store.Served(ctx, string(b.Tool), d.machine.id)
	if err != nil {
		return out, err
	}
	i := slices.IndexFunc(served, func(a store.Serving) bool { return a.Name == string(b.Agent) })
	if i < 0 {
		return out, wrongField("agent", errcode.FieldUnknown)
	}
	values := d.with(served[i].On.ID)
	r := s.sender.Send(ctx, &d.template, values, webhook.Message{Text: transport.TestLine, App: app, ID: "test-" + strconv.FormatInt(s.now().UnixMilli(), 10)}, reachOf(&d.template, values))
	asStored := was != nil
	for _, v := range b.Values {
		asStored = asStored && v.IsZero()
	}
	if asStored && r.Outcome == webhook.Accepted {
		if err := s.store.RefuseKey(ctx, was.ID, "", time.Time{}, 0); err != nil {
			return out, err
		}
		s.tools.drop(was.ID) // what it took for nobody before, it can take now
	}
	out = Tested{Outcome: r.Outcome.String(), Reason: r.Reason.String(), Cause: r.Cause, Status: wire.Count(r.Status)}
	s.log.InfoContext(ctx, "connections.connection.tested", "server", cmp.Or(d.server, r.Host), "outcome", out.Outcome, "reason", out.Reason, "status", r.Status)
	return out, nil
}

// ofConnections are what is wrong with the connections, and the names of all for the numbers.
func (s *Server) ofConnections(ctx context.Context) (all []health.Condition, names []string, err error) {
	connections, err := s.store.Connections(ctx)
	for i := range connections {
		c := &connections[i]
		names = append(names, c.Name)
		var its []health.Condition
		if t := s.tools.get(c.ID); c.Active && c.Again() {
			its = []health.Condition{condition(condConnectionKey)}
		} else if c.Active && t != nil {
			its = t.conditions()
		}
		for _, one := range its {
			one.ID = c.Name
			all = append(all, one)
		}
	}
	return all, names, err
}
