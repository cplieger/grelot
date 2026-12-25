package provider

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/cplieger/grelot/v2/internal/yamlite"
)

const (
	defaultLine    = "{{.Line}}"
	defaultEndExit = 1
	// watcherLayer is the layer of every door: each runs in a watcher.
	watcherLayer = 2

	keyName    = "name"
	keyExtends = "extends"
	keyDetect  = "detect"
	keyLine    = "line"
	keyEnd     = "end"
	keyEndExit = "end_exit"
	keyHold    = "hold"
	keyIdle    = "idle"
	keyOneShot = "one_shot"

	problemRequired  = "required"
	problemEnvName   = "not an environment variable name"
	problemNotEmpty  = "must not be empty"
	problemStdinPath = "not a stdin field path"
	problemTransport = "must be exec, stdout or exit"
)

var (
	nameRE      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,47}$`)
	envNameRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	stdinPathRE = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*$`)
)

// loadError is a provider file refused at load. Key is where in the file the
// problem is, empty for the whole file; Problem quotes no template or header
// value, so the error is safe to log.
type loadError struct {
	Provider string
	Key      string
	Problem  string
}

func (e *loadError) Error() string {
	if e.Key == "" {
		return fmt.Sprintf("provider %s: %s", e.Provider, e.Problem)
	}
	return fmt.Sprintf("provider %s: %s: %s", e.Provider, e.Key, e.Problem)
}

// doorKey lists the keys a door of one transport takes beyond the common ones.
type doorKey struct {
	required []string
	optional []string
}

var commonDoorKeys = []string{keyName, "layer", "transport", "start", "asset", "notes"}

// doorKeys is the one list of transport keys; a key of another transport is
// refused like an unknown one.
var doorKeys = map[Transport]doorKey{
	TransportExec:   {required: []string{"argv"}},
	TransportStdout: {optional: []string{keyLine, keyHold, keyIdle, keyEnd, keyEndExit}},
	TransportExit:   {optional: []string{keyLine, keyHold, keyIdle, keyEnd, keyEndExit}},
}

// loaded, when set, sees every file Load reads; the tests compare each
// one's decoding with go-yaml's.
var loaded func(data []byte)

// Load decodes and checks one provider file. name is the file's name without
// its .yaml extension, and must equal the file's name key. The file never
// reads the environment: a ${…} reference in it is refused, named.
func Load(name string, data []byte) (*Provider, error) {
	fail := func(key, problem string) error { return &loadError{Provider: name, Key: key, Problem: problem} }
	if loaded != nil {
		loaded(data)
	}
	p := &Provider{}
	root, err := yamlite.Parse(data)
	if err == nil {
		if err = root.Decode(p); err != nil {
			if le := unknownTransport(root); le != nil {
				le.Provider = name
				return nil, le
			}
		}
	}
	if err != nil {
		return nil, fail("", err.Error())
	}
	if unresolved := root.Refs(); len(unresolved) > 0 {
		return nil, fail("", "environment references are not allowed: ${"+strings.Join(unresolved, "}, ${")+"}")
	}
	raw := presence(root)
	p.set = raw.top
	if err := p.check(name, raw.doors); err != nil {
		if le, ok := errors.AsType[*loadError](err); ok {
			le.Provider = name
		}
		return nil, err
	}
	p.applyDefaults(raw.doors)
	if err := p.compile(raw.doors); err != nil {
		if le, ok := errors.AsType[*loadError](err); ok {
			le.Provider = name
		}
		return nil, err
	}
	return p, nil
}

// unknownTransport refuses the first door whose transport is none of the
// three. It is asked when a file does not decode: such a door often carries
// keys of its own, and its transport is what to say.
func unknownTransport(root *yamlite.Node) *loadError {
	doors := root.Get("doors")
	if doors.IsNull() {
		return nil
	}
	i := 0
	for _, d := range doors.Content {
		if d.IsNull() {
			continue
		}
		if t := d.Get("transport"); !t.IsNull() {
			if _, ok := doorKeys[Transport(t.Value)]; !ok {
				return &loadError{Key: fmt.Sprintf("doors[%d].transport", i), Problem: problemTransport}
			}
		}
		i++
	}
	return nil
}

// rawKeys records which keys the file spelled, top level and per door, since
// a zero value cannot tell a key left out from one set empty.
type rawKeys struct {
	top   map[string]bool
	doors []map[string]bool
}

// presence reads the keys root spells: doors counts only when it holds a
// list, so a null doors inherits as an absent one does.
func presence(root *yamlite.Node) rawKeys {
	r := rawKeys{top: map[string]bool{}}
	for _, k := range root.Keys() {
		if k != "doors" {
			r.top[k] = true
		}
	}
	doors := root.Get("doors")
	if doors.IsNull() {
		return r
	}
	r.top["doors"] = true
	for _, d := range doors.Content {
		if d.IsNull() {
			// The decoder leaves a null door out; its keys must line up.
			continue
		}
		keys := map[string]bool{}
		for _, k := range d.Keys() {
			keys[k] = true
		}
		r.doors = append(r.doors, keys)
	}
	return r
}

func (p *Provider) check(name string, doorSets []map[string]bool) error {
	if err := p.checkName(name); err != nil {
		return err
	}
	switch p.Evidence {
	case "", evidenceMeasured, EvidenceDocumented, evidenceUnverified:
	default:
		return &loadError{Key: "evidence", Problem: "must be measured, documented or unverified"}
	}
	for i, v := range p.Detect.Env {
		if !envNameRE.MatchString(v) {
			return &loadError{Key: fmt.Sprintf("detect.env[%d]", i), Problem: problemEnvName}
		}
	}
	if err := p.Session.check(); err != nil {
		return err
	}
	if err := p.OneShot.check(); err != nil {
		return err
	}
	// A file that extends another may inherit session.process, so resolve
	// checks it after the merge.
	if p.Extends == "" {
		if err := p.checkOneShotProcess(); err != nil {
			return err
		}
	}
	if err := checkDoors(p.Doors, doorSets); err != nil {
		return err
	}
	return p.Hooks.check()
}

func (p *Provider) checkName(name string) error {
	switch {
	case p.Name == "":
		return &loadError{Key: keyName, Problem: problemRequired}
	case !nameRE.MatchString(p.Name):
		return &loadError{Key: keyName, Problem: "must match " + nameRE.String()}
	case p.Name != name:
		return &loadError{Key: keyName, Problem: fmt.Sprintf("is %q but the file is named %q", p.Name, name+".yaml")}
	case p.Extends != "" && !nameRE.MatchString(p.Extends):
		return &loadError{Key: keyExtends, Problem: "must match " + nameRE.String()}
	case p.Extends == p.Name:
		return &loadError{Key: keyExtends, Problem: "a provider cannot extend itself"}
	case p.Extends != "" && p.set[keyDetect]:
		return &loadError{Key: keyDetect, Problem: "a file that extends another is chosen only by name"}
	}
	return nil
}

func (o *OneShot) check() error {
	for _, name := range slices.Sorted(maps.Keys(o.Env)) {
		key := keyOneShot + ".env." + name
		switch values := o.Env[name]; {
		case !envNameRE.MatchString(name):
			return &loadError{Key: keyOneShot + ".env", Problem: fmt.Sprintf("%q is %s", name, problemEnvName)}
		case len(values) == 0:
			return &loadError{Key: key, Problem: "needs at least one value"}
		case slices.Contains(values, ""):
			return &loadError{Key: key, Problem: "a value must not be empty"}
		}
	}
	for i, arg := range o.Args {
		key := fmt.Sprintf("%s.args[%d]", keyOneShot, i)
		name, _, valued := strings.Cut(arg, "=")
		switch {
		case arg == "":
			return &loadError{Key: key, Problem: problemNotEmpty}
		case valued && strings.Trim(name, "-") == "":
			return &loadError{Key: key, Problem: "needs the option's name before ="}
		case strings.Trim(arg, "-") == "":
			return &loadError{Key: key, Problem: "needs the option's name"}
		case valued && !strings.HasPrefix(arg, "-"):
			return &loadError{Key: key, Problem: "holds =, so it names an option and starts with -"}
		}
	}
	return nil
}

func (p *Provider) checkOneShotProcess() error {
	if len(p.OneShot.Args) > 0 && len(p.Session.Process) == 0 {
		return &loadError{Provider: p.Name, Key: keyOneShot + ".args", Problem: "needs session.process, the ancestors it reads"}
	}
	return nil
}

func (s *Session) check() error {
	if s.Env != "" && !envNameRE.MatchString(s.Env) {
		return &loadError{Key: "session.env", Problem: problemEnvName}
	}
	if s.Stdin != "" && !stdinPathRE.MatchString(s.Stdin) {
		return &loadError{Key: "session.stdin", Problem: problemStdinPath}
	}
	if s.HooksWithoutEnv && (s.Env == "" || s.Stdin == "") {
		return &loadError{Key: "session.hooks_without_env", Problem: "needs session.env and session.stdin"}
	}
	if err := s.checkProcesses(); err != nil {
		return err
	}
	if a := s.StayAlive; a != nil {
		if !envNameRE.MatchString(a.Env) {
			return &loadError{Key: "session.stay_alive.env", Problem: problemEnvName}
		}
		if a.Text == "" {
			return &loadError{Key: "session.stay_alive.text", Problem: problemRequired}
		}
	}
	if s.Record != nil {
		return s.Record.check()
	}
	return nil
}

func (s *Session) checkProcesses() error {
	for i, proc := range s.Process {
		if proc == "" || strings.ContainsAny(proc, `/\`) {
			return &loadError{Key: fmt.Sprintf("session.process[%d]", i), Problem: "must be a process name with no directory"}
		}
	}
	if len(s.ProcessShared) > 0 && len(s.Process) == 0 {
		return &loadError{Key: "session.process_shared", Problem: "needs session.process"}
	}
	for i, arg := range s.ProcessShared {
		if arg == "" {
			return &loadError{Key: fmt.Sprintf("session.process_shared[%d]", i), Problem: problemNotEmpty}
		}
	}
	return nil
}

func (r *Record) check() error {
	if r.DirEnv == "" && r.DirDefault == "" {
		return &loadError{Key: "session.record", Problem: "needs dir_env or dir_default"}
	}
	if r.DirEnv != "" && !envNameRE.MatchString(r.DirEnv) {
		return &loadError{Key: "session.record.dir_env", Problem: problemEnvName}
	}
	if r.Glob == "" {
		return &loadError{Key: keyRecordGlob, Problem: problemRequired}
	}
	for key, path := range map[string]string{"parent": r.Parent, "reason": r.Reason} {
		if !stdinPathRE.MatchString(path) {
			return &loadError{Key: "session.record." + key, Problem: "required, a JSON field path"}
		}
	}
	return nil
}

func checkDoors(doors []Door, sets []map[string]bool) error {
	seen := map[string]bool{}
	for i := range doors {
		d := &doors[i]
		key := fmt.Sprintf("doors[%d]", i)
		if err := d.check(sets[i]); err != nil {
			if le, ok := errors.AsType[*loadError](err); ok {
				le.Key = key + "." + le.Key
			}
			return err
		}
		if seen[d.Name] {
			return &loadError{Key: key + ".name", Problem: fmt.Sprintf("door %q appears twice", d.Name)}
		}
		seen[d.Name] = true
	}
	return nil
}

func (d *Door) check(set map[string]bool) error {
	if !nameRE.MatchString(d.Name) {
		return &loadError{Key: keyName, Problem: "required, must match " + nameRE.String()}
	}
	keys, ok := doorKeys[d.Transport]
	if !ok {
		return &loadError{Key: "transport", Problem: problemTransport}
	}
	if d.Layer != watcherLayer {
		return &loadError{Key: "layer", Problem: fmt.Sprintf("a %s door is layer %d", d.Transport, watcherLayer)}
	}
	for k := range set {
		if !slices.Contains(commonDoorKeys, k) && !slices.Contains(keys.required, k) && !slices.Contains(keys.optional, k) {
			return &loadError{Key: k, Problem: fmt.Sprintf("not a key of the %s transport", d.Transport)}
		}
	}
	for _, k := range keys.required {
		if !set[k] {
			return &loadError{Key: k, Problem: fmt.Sprintf("required for the %s transport", d.Transport)}
		}
	}
	if d.Asset != "" && (!fs.ValidPath(d.Asset) || d.Asset == ".") {
		return &loadError{Key: "asset", Problem: "must be a relative path inside the providers folder"}
	}
	switch d.Transport {
	case TransportExec:
		return d.checkExec()
	default:
		return d.checkLine(set)
	}
}

func (d *Door) checkExec() error {
	if len(d.Argv) == 0 || d.Argv[0] == "" {
		return &loadError{Key: "argv", Problem: "needs a program as its first argument"}
	}
	return nil
}

func (d *Door) checkLine(set map[string]bool) error {
	if set[keyHold] {
		if d.Hold <= 0 {
			return &loadError{Key: keyHold, Problem: "must be a positive duration"}
		}
		if !set[keyIdle] || d.Idle == "" {
			return &loadError{Key: keyHold, Problem: "needs idle, the output printed when the hold lapses"}
		}
	} else if set[keyIdle] {
		return &loadError{Key: keyIdle, Problem: "needs hold"}
	}
	if d.EndExit < 0 || d.EndExit > 255 {
		return &loadError{Key: keyEndExit, Problem: "must be an exit code from 0 to 255"}
	}
	return nil
}

func (h *Hooks) check() error {
	roles := []struct {
		check interface{ check() error }
		key   string
	}{
		{key: "session_start", check: h.SessionStart},
		{key: "prompt", check: h.Prompt},
		{key: "stop", check: h.Stop},
		{key: "turn_end", check: h.TurnEnd},
		{key: "session_end", check: h.SessionEnd},
		{key: "subagent_stop", check: h.SubagentStop},
		{key: "guard", check: h.Guard},
	}
	if h.LostFix != "" && (strings.TrimSpace(h.LostFix) == "" || strings.ContainsFunc(h.LostFix, unicode.IsControl)) {
		return &loadError{Key: "hooks.lost_fix", Problem: "must be one line of text"}
	}
	if h.Version < 0 || h.Version > MaxHooksVersion {
		return &loadError{Key: "hooks.version", Problem: fmt.Sprintf("must be 0 to %d", MaxHooksVersion)}
	}
	for _, r := range roles {
		if err := r.check.check(); err != nil {
			if le, ok := errors.AsType[*loadError](err); ok {
				le.Key = "hooks." + r.key + "." + le.Key
			}
			return err
		}
	}
	return nil
}

// Each role's check takes a nil receiver for a role the file leaves out.

func (r *SessionStartRole) check() error {
	if r == nil {
		return nil
	}
	if r.TakeOverEveryStart && r.Source != nil && len(r.Source.TakeOver) > 0 {
		return &loadError{Key: "take_over_every_start", Problem: "already covers every source; leave out source.take_over"}
	}
	if r.ContextLimit < 0 {
		return &loadError{Key: "context_limit", Problem: "must be a byte count, or 0 for no limit"}
	}
	return firstErr(r.checkRole(), r.Stdin.check(), checkOutput("outputs.context", r.Outputs.Context), r.Source.check())
}

func (r *StopRole) check() error {
	if r == nil {
		return nil
	}
	return firstErr(r.checkRole(), r.Stdin.check(), checkOutput("outputs.block", r.Outputs.Block), checkOutput("outputs.notice", r.Outputs.Notice))
}

func (r *LifecycleRole) check() error {
	if r == nil {
		return nil
	}
	return firstErr(r.checkRole(), r.Stdin.check())
}

func (r *SubagentStopRole) check() error {
	if r == nil {
		return nil
	}
	return firstErr(r.checkRole(), checkPath("stdin.agent_id", r.Stdin.AgentID), checkPath("stdin.session", r.Stdin.Session))
}

func (r *GuardRole) check() error {
	if r == nil {
		return nil
	}
	if len(r.When) == 0 {
		return &loadError{Key: "when", Problem: "required, the stdin values that mark the host's file-write tools"}
	}
	if r.ContextLimit < 0 {
		return &loadError{Key: "context_limit", Problem: "must be a byte count, or 0 for no limit"}
	}
	if err := firstErr(r.checkRole(), r.Stdin.check(), checkOutput("outputs.context", r.Outputs.Context)); err != nil {
		return err
	}
	// The guard only informs, and only stdout at exit 0 carries context: a
	// non-zero exit is how a hook blocks or denies the call, exit 2 alone on
	// some hosts and any on others.
	switch o := r.Outputs.Context; {
	case o == nil:
		return &loadError{Key: "outputs.context", Problem: problemRequired}
	case o.Exit != 0:
		return &loadError{Key: "outputs.context.exit", Problem: "must be 0, since the guard never stops the write"}
	case o.Stream == StreamStderr:
		return &loadError{Key: "outputs.context.stream", Problem: "must be stdout, the stream a host reads context from"}
	}
	return nil
}

func (s GuardStdin) check() error {
	if len(s.Paths) == 0 && s.Patch == "" {
		return &loadError{Key: "stdin", Problem: "needs paths or patch, where the written files are"}
	}
	for i, p := range s.Paths {
		if !stdinPathRE.MatchString(p) {
			return &loadError{Key: fmt.Sprintf("stdin.paths[%d]", i), Problem: problemStdinPath}
		}
	}
	if (s.Patch == "") != (s.Cwd == "") {
		return &loadError{Key: "stdin.cwd", Problem: "goes with patch, the directory its relative paths are under"}
	}
	return firstErr(checkPath("stdin.agent_id", s.AgentID), checkPath("stdin.patch", s.Patch), checkPath("stdin.cwd", s.Cwd))
}

func (r *PromptRole) check() error {
	if r == nil {
		return nil
	}
	if err := firstErr(r.checkRole(), checkPath("stdin.agent_id", r.Stdin.AgentID), checkPath("stdin.prompt", r.Stdin.Prompt),
		checkOutput("outputs.context", r.Outputs.Context), checkOutput("outputs.block", r.Outputs.Block)); err != nil {
		return err
	}
	if r.Signal == "" {
		return nil
	}
	re, err := regexp.Compile(r.Signal)
	if err != nil {
		return &loadError{Key: "signal", Problem: "not an RE2 pattern"}
	}
	if re.SubexpIndex("line") < 0 {
		return &loadError{Key: "signal", Problem: "needs a named group (?P<line>...)"}
	}
	r.signal = re
	return nil
}

func (r *Role) checkRole() error {
	if r.Event == "" {
		return &loadError{Key: "event", Problem: "required, the host's event name"}
	}
	if r.Budget < 0 || r.Budget > DefaultBudget {
		return &loadError{Key: "budget", Problem: "must be at most " + DefaultBudget.String() + ", the default budget"}
	}
	for path, values := range r.When {
		if !stdinPathRE.MatchString(path) {
			return &loadError{Key: "when", Problem: fmt.Sprintf("%q is not a stdin field path", path)}
		}
		if len(values) == 0 {
			return &loadError{Key: "when." + path, Problem: "needs at least one value"}
		}
	}
	return nil
}

func (s Stdin) check() error { return checkPath("stdin.agent_id", s.AgentID) }

func (s *Source) check() error {
	if s == nil {
		return nil
	}
	if !stdinPathRE.MatchString(s.Path) {
		return &loadError{Key: "source.path", Problem: "required, a stdin field path"}
	}
	return nil
}

func checkPath(key, path string) error {
	if path != "" && !stdinPathRE.MatchString(path) {
		return &loadError{Key: key, Problem: problemStdinPath}
	}
	return nil
}

func checkOutput(key string, o *Output) error {
	if o == nil {
		return nil
	}
	if o.Text == "" {
		return &loadError{Key: key + ".text", Problem: problemRequired}
	}
	switch o.Stream {
	case "", StreamStdout, StreamStderr:
	default:
		return &loadError{Key: key + ".stream", Problem: "must be stdout or stderr"}
	}
	if o.Exit < 0 || o.Exit > 255 {
		return &loadError{Key: key + ".exit", Problem: "must be an exit code from 0 to 255"}
	}
	return nil
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *Provider) applyDefaults(doorSets []map[string]bool) {
	for i := range p.Doors {
		p.Doors[i].applyDefaults(doorSets[i])
	}
	for _, o := range p.Hooks.outputs() {
		if o.Stream == "" {
			o.Stream = StreamStdout
		}
	}
}

// roleOutput is one output a file spells, with its key below hooks.
type roleOutput struct {
	*Output
	key string
}

func (d *Door) applyDefaults(set map[string]bool) {
	switch d.Transport {
	case TransportStdout, TransportExit:
		if !set[keyLine] {
			d.Line = defaultLine
		}
		if !set[keyEnd] {
			d.End = d.Line
		}
		if !set[keyEndExit] {
			d.EndExit = defaultEndExit
		}
	case TransportExec:
		// An exec door has no defaulted key: argv is required.
	}
}

// outputs lists every output the file spells, for defaults and checks that
// apply to all of them.
func (h *Hooks) outputs() []roleOutput {
	var out []roleOutput
	if r := h.SessionStart; r != nil {
		out = append(out, roleOutput{r.Outputs.Context, "session_start.outputs.context"})
	}
	if r := h.Prompt; r != nil {
		out = append(out, roleOutput{r.Outputs.Context, "prompt.outputs.context"}, roleOutput{r.Outputs.Block, "prompt.outputs.block"})
	}
	if r := h.Stop; r != nil {
		out = append(out, roleOutput{r.Outputs.Block, "stop.outputs.block"}, roleOutput{r.Outputs.Notice, "stop.outputs.notice"})
	}
	if r := h.Guard; r != nil {
		out = append(out, roleOutput{r.Outputs.Context, "guard.outputs.context"})
	}
	return slices.DeleteFunc(out, func(o roleOutput) bool { return o.Output == nil })
}
