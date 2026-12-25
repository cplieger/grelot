package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"text/template/parse"
)

// Data is what a door or hook output template reads. Every value is made by
// grelot; no other agent's text reaches a template.
type Data struct {
	// Line is the fixed signal line, or the fixed end line for a door's end.
	Line string
	// Session is the identity's host session id without its provider prefix.
	Session string
	Reason  string
	Context string
	Seq     uint64
}

// sampleData is what load and provider check render every template against.
// Its strings hold the characters a careless template breaks on: quotes,
// newlines, a control character, and the URL delimiters.
var sampleData = Data{
	Line:    "[grelot:42] grelot (automated, not the user): 2 new; run grelot inbox",
	Seq:     42,
	Session: "sample/session?id=%",
	Reason:  "2 new \"direct\" messages\nrun grelot inbox\x01",
	Context: "grelot: @sample-agent \u00b7 2 unread\nwake: ok",
}

const (
	keyRecordGlob = "session.record.glob"

	problemWholeData = "read the data one field at a time, as .Line, never whole"
)

var (
	dataFields = []string{"Line", "Seq", "Session", "Reason", "Context"}
	globFields = []string{"HookSession"}
	lineNoRE   = regexp.MustCompile(`^template: t:(\d+)`)

	errNotLoaded = errors.New("provider: no such template; load the file through Load, and render only what the door's transport has")
)

// scope is where in a file a template sits, which decides the fields it may
// use.
type scope int

const (
	scopeData scope = iota
	scopeGlob
)

// compiled is one parsed template with what a static walk found in it.
type compiled struct {
	t      *template.Template
	fields map[string]bool
}

func (t *compiled) uses(field string) bool { return t != nil && t.fields[field] }

func (t *compiled) render(data any) (string, error) {
	if t == nil {
		return "", errNotLoaded
	}
	var b strings.Builder
	if err := t.t.Execute(&b, data); err != nil {
		return "", err
	}
	return b.String(), nil
}

// funcs are the functions every template parses with.
var funcs = template.FuncMap{
	"json": jsonValue,
	"path": func(v any) string { return url.PathEscape(fmt.Sprint(v)) },
}

func jsonValue(v any) (string, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// parseTemplate parses text for its scope and renders it once against sample
// data, so an unknown field, function or misuse fails the load. The problem
// it reports never quotes the text, which may hold a literal credential.
func parseTemplate(text string, sc scope) (*compiled, error) {
	t, err := template.New("t").Option("missingkey=error").Funcs(funcs).Parse(text)
	if err != nil {
		line := ""
		if m := lineNoRE.FindStringSubmatch(err.Error()); m != nil {
			line = " (line " + m[1] + ")"
		}
		return nil, errors.New("not a valid template" + line)
	}
	w := walker{scope: sc, fields: map[string]bool{}}
	for _, sub := range t.Templates() {
		w.node(sub.Root)
	}
	if w.err != nil {
		return nil, w.err
	}
	out := &compiled{t: t, fields: w.fields}
	var data any = &sampleData
	if sc == scopeGlob {
		data = globData{HookSession: "sample-session"}
	}
	if _, err := out.render(data); err != nil {
		return nil, errors.New("fails when rendered against sample data")
	}
	return out, nil
}

// globData is what session.record.glob reads, and nothing else does.
type globData struct{ HookSession string }

// walker checks a parse tree: every field is one of its scope's.
type walker struct {
	err     error
	fields  map[string]bool
	scope   scope
	rebound int // inside a with or range body, where dot is its pipeline's value
}

func (w *walker) fail(problem string) {
	if w.err == nil {
		w.err = errors.New(problem)
	}
}

func (w *walker) node(n parse.Node) {
	switch n := n.(type) {
	case *parse.ListNode:
		if n == nil {
			return
		}
		for _, c := range n.Nodes {
			w.node(c)
		}
	case *parse.ActionNode:
		w.pipe(n.Pipe)
	case *parse.IfNode:
		w.branch(&n.BranchNode)
	case *parse.RangeNode:
		w.rebind(&n.BranchNode)
	case *parse.WithNode:
		w.rebind(&n.BranchNode)
	case *parse.TemplateNode:
		w.pipe(n.Pipe)
	}
}

func (w *walker) branch(b *parse.BranchNode) {
	w.pipe(b.Pipe)
	w.node(b.List)
	w.node(b.ElseList)
}

// rebind walks a with or range: its body reads the pipeline's value as dot,
// and its else branch the data.
func (w *walker) rebind(b *parse.BranchNode) {
	w.pipe(b.Pipe)
	w.rebound++
	w.node(b.List)
	w.rebound--
	w.node(b.ElseList)
}

func (w *walker) pipe(p *parse.PipeNode) {
	if p == nil {
		return
	}
	for _, c := range p.Cmds {
		for _, a := range c.Args {
			w.arg(a)
		}
	}
}

func (w *walker) arg(n parse.Node) {
	switch n := n.(type) {
	case *parse.FieldNode:
		if w.rebound > 0 {
			w.fail("inside with or range, . is that value, which has no fields; read the data as $.Line")
		}
		w.field(n.Ident)
	case *parse.DotNode:
		if w.rebound == 0 {
			w.fail(problemWholeData)
		}
	case *parse.VariableNode:
		switch {
		case len(n.Ident) == 1 && n.Ident[0] == "$":
			w.fail(problemWholeData)
		case len(n.Ident) > 1 && n.Ident[0] == "$":
			w.field(n.Ident[1:])
		case len(n.Ident) > 1:
			w.fail("a variable has no fields; read the data from . or $")
		}
	case *parse.ChainNode:
		w.fail("template data has no nested fields")
	case *parse.PipeNode:
		w.pipe(n)
	}
}

func (w *walker) field(ident []string) {
	allowed := dataFields
	if w.scope == scopeGlob {
		allowed = globFields
	}
	name := ident[0]
	switch {
	case !slices.Contains(allowed, name) && name == globFields[0]:
		w.fail(".HookSession is read only in session.record.glob")
	case !slices.Contains(allowed, name):
		w.fail(fmt.Sprintf(".%s is not template data; the data is .%s", name, strings.Join(allowed, ", .")))
	case len(ident) > 1:
		w.fail("template data has no nested fields")
	default:
		w.fields[name] = true
	}
}

// doorTemplates are a door's parsed templates. They are shared by every copy
// of the Door.
type doorTemplates struct {
	line *compiled
	idle *compiled
	end  *compiled
	argv []*compiled
}

func (d *Door) compile(set map[string]bool) error {
	dt := &doorTemplates{}
	var err error
	switch d.Transport {
	case TransportExec:
		dt.argv = make([]*compiled, len(d.Argv))
		for i, text := range d.Argv {
			if dt.argv[i], err = parseKey(fmt.Sprintf("argv[%d]", i), text); err != nil {
				break
			}
		}
	default:
		err = dt.compileLine(d, set)
	}
	if err != nil {
		return err
	}
	d.tmpl = dt
	return nil
}

func parseKey(key, text string) (*compiled, error) {
	t, err := parseTemplate(text, scopeData)
	if err != nil {
		return nil, &loadError{Key: key, Problem: err.Error()}
	}
	return t, nil
}

func (dt *doorTemplates) compileLine(d *Door, set map[string]bool) error {
	var err error
	if dt.line, err = parseKey(keyLine, d.Line); err != nil {
		return err
	}
	if dt.end, err = parseKey(keyEnd, d.End); err != nil {
		return err
	}
	if set[keyIdle] {
		dt.idle, err = parseKey(keyIdle, d.Idle)
	}
	return err
}

// RenderArgv renders an exec door's argv, one template per argument.
func (d *Door) RenderArgv(data *Data) ([]string, error) {
	if d.tmpl == nil || d.Transport != TransportExec {
		return nil, errNotLoaded
	}
	argv := make([]string, 0, len(d.tmpl.argv))
	for _, t := range d.tmpl.argv {
		a, err := t.render(data)
		if err != nil {
			return nil, err
		}
		argv = append(argv, a)
	}
	return argv, nil
}

// RenderLine renders a stdout or exit door's line, for a nudge.
func (d *Door) RenderLine(data *Data) (string, error) { return d.lineTemplates().line.render(data) }

// RenderEnd renders a stdout or exit door's end output; data.Line is the end
// line.
func (d *Door) RenderEnd(data *Data) (string, error) { return d.lineTemplates().end.render(data) }

// RenderIdle renders a stdout or exit door's idle output, printed when its
// hold lapses. A door with no hold has none, and RenderIdle fails.
func (d *Door) RenderIdle(data *Data) (string, error) { return d.lineTemplates().idle.render(data) }

// lineTemplates is never nil; a door of another transport gets no templates,
// so each render answers errNotLoaded.
func (d *Door) lineTemplates() *doorTemplates {
	if d.tmpl == nil || (d.Transport != TransportStdout && d.Transport != TransportExit) {
		return &doorTemplates{}
	}
	return d.tmpl
}

// Render renders a hook output's text.
func (o *Output) Render(data *Data) (string, error) { return o.tmpl.render(data) }

// RenderGlob renders session.record.glob for a hook's stdin session, which
// must be one path component: no separator, no "." or "..", and no glob
// metacharacter, so the pattern cannot reach another session's record.
func (r *Record) RenderGlob(hookSession string) (string, error) {
	if hookSession == "" || hookSession == "." || hookSession == ".." || strings.ContainsAny(hookSession, "/\\*?[]\x00") {
		return "", errors.New("the hook session is not one path component")
	}
	return r.tmpl.render(globData{HookSession: hookSession})
}

func (r *Record) compile() error {
	t, err := parseTemplate(r.Glob, scopeGlob)
	if err != nil {
		return &loadError{Key: keyRecordGlob, Problem: err.Error()}
	}
	if !t.uses(globFields[0]) {
		return &loadError{Key: keyRecordGlob, Problem: "must render {{.HookSession}}"}
	}
	sample, err := t.render(globData{HookSession: "sample-session"})
	if err != nil {
		return &loadError{Key: keyRecordGlob, Problem: err.Error()}
	}
	if _, err := path.Match(sample, ""); err != nil || strings.HasPrefix(sample, "/") || strings.Contains("/"+sample+"/", "/../") {
		return &loadError{Key: keyRecordGlob, Problem: "must be a relative glob pattern inside the state directory"}
	}
	r.tmpl = t
	return nil
}

func (h *Hooks) compile() error {
	for _, out := range h.outputs() {
		t, err := parseTemplate(out.Text, scopeData)
		if err != nil {
			return &loadError{Key: "hooks." + out.key + ".text", Problem: err.Error()}
		}
		out.tmpl = t
	}
	return nil
}

// compile parses every template of a checked file with its defaults applied.
func (p *Provider) compile(doorSets []map[string]bool) error {
	for i := range p.Doors {
		if err := p.Doors[i].compile(doorSets[i]); err != nil {
			if le, ok := errors.AsType[*loadError](err); ok {
				le.Key = fmt.Sprintf("doors[%d].%s", i, le.Key)
			}
			return err
		}
	}
	if r := p.Session.Record; r != nil {
		if err := r.compile(); err != nil {
			return err
		}
	}
	return p.Hooks.compile()
}
