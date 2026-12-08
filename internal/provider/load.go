package provider

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/cplieger/go/yamlenv"
	"go.yaml.in/yaml/v4"
)

const (
	minDedupeWindow = 60 * time.Second
	defaultLine     = "{{.Line}}"
	defaultEndExit  = 1

	keyName    = "name"
	keyExtends = "extends"
	keyDetect  = "detect"
	keyLine    = "line"
	keyEnd     = "end"
	keyEndExit = "end_exit"
	keyHold    = "hold"
	keyIdle    = "idle"
	keyURL     = "url"
	keyHeaders = "headers"
	keyOneShot = "one_shot"

	keyDedupeWindow = "dedupe_window"

	problemRequired  = "required"
	problemEnvName   = "not an environment variable name"
	problemNotEmpty  = "must not be empty"
	problemStdinPath = "not a stdin field path"
)

var (
	nameRE      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,47}$`)
	envNameRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	stdinPathRE = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*$`)
	headerRE    = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
)

// LoadError is a provider file refused at load. Key is where in the file the
// problem is, empty for the whole file; Problem quotes no template or header
// value, so the error is safe to log.
type LoadError struct {
	Provider string
	Key      string
	Problem  string
}

func (e *LoadError) Error() string {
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
	TransportHTTP:   {required: []string{keyURL, "body"}, optional: []string{"match", keyHeaders, keyDedupeWindow, "gone"}},
	TransportExec:   {required: []string{"argv"}},
	TransportStdout: {optional: []string{keyLine, keyHold, keyIdle, keyEnd, keyEndExit}},
	TransportExit:   {optional: []string{keyLine, keyHold, keyIdle, keyEnd, keyEndExit}},
}

var doorLayer = map[Transport]int{
	TransportHTTP: 1, TransportExec: 2, TransportStdout: 2, TransportExit: 2,
}

// Load decodes and checks one provider file. name is the file's name without
// its .yaml extension, and must equal the file's name key. The file never
// reads the environment: a ${…} reference in it is refused, named.
func Load(name string, data []byte) (*Provider, error) {
	fail := func(key, problem string) error { return &LoadError{Provider: name, Key: key, Problem: problem} }
	p := &Provider{}
	unresolved, err := yamlenv.Load(data, p, func(string) bool { return true },
		yamlenv.WithLookupEnv(func(string) (string, bool) { return "", false }),
		yamlenv.WithSanitizeOptions(yamlenv.WithUnknownKeyEcho(true)))
	if err != nil {
		return nil, fail("", err.Error())
	}
	if len(unresolved) > 0 {
		return nil, fail("", "environment references are not allowed: ${"+strings.Join(unresolved, "}, ${")+"}")
	}
	raw, err := presence(data)
	if err != nil {
		return nil, fail("", err.Error())
	}
	p.set = raw.top
	if err := p.check(name, raw.doors); err != nil {
		if le, ok := errors.AsType[*LoadError](err); ok {
			le.Provider = name
		}
		return nil, err
	}
	p.applyDefaults(raw.doors)
	if err := p.compile(raw.doors); err != nil {
		if le, ok := errors.AsType[*LoadError](err); ok {
			le.Provider = name
		}
		return nil, err
	}
	for i := range p.Doors {
		p.Doors[i].index = i
	}
	slices.SortStableFunc(p.Doors, func(a, b Door) int { return a.Layer - b.Layer })
	return p, nil
}

// rawKeys records which keys the file spelled, top level and per door, since
// a zero value cannot tell a key left out from one set empty.
type rawKeys struct {
	top   map[string]bool
	doors []map[string]bool
}

func presence(data []byte) (rawKeys, error) {
	var doc struct {
		Top   map[string]any   `yaml:",inline"`
		Doors []map[string]any `yaml:"doors"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return rawKeys{}, yamlenv.SanitizeDecodeError(err)
	}
	r := rawKeys{top: map[string]bool{}}
	for k := range doc.Top {
		r.top[k] = true
	}
	if doc.Doors != nil {
		r.top["doors"] = true
	}
	for _, d := range doc.Doors {
		keys := map[string]bool{}
		for k := range d {
			keys[k] = true
		}
		r.doors = append(r.doors, keys)
	}
	return r, nil
}

func (p *Provider) check(name string, doorSets []map[string]bool) error {
	if err := p.checkName(name); err != nil {
		return err
	}
	switch p.Evidence {
	case "", EvidenceMeasured, EvidenceDocumented, evidenceUnverified:
	default:
		return &LoadError{Key: "evidence", Problem: "must be measured, documented or unverified"}
	}
	if err := p.checkDetect(); err != nil {
		return err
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
		return &LoadError{Key: keyName, Problem: problemRequired}
	case !nameRE.MatchString(p.Name):
		return &LoadError{Key: keyName, Problem: "must match " + nameRE.String()}
	case p.Name != name:
		return &LoadError{Key: keyName, Problem: fmt.Sprintf("is %q but the file is named %q", p.Name, name+".yaml")}
	case p.Extends != "" && !nameRE.MatchString(p.Extends):
		return &LoadError{Key: keyExtends, Problem: "must match " + nameRE.String()}
	case p.Extends == p.Name:
		return &LoadError{Key: keyExtends, Problem: "a provider cannot extend itself"}
	}
	return nil
}

func (p *Provider) checkDetect() error {
	d := &p.Detect
	for i, v := range d.Env {
		if !envNameRE.MatchString(v) {
			return &LoadError{Key: fmt.Sprintf("detect.env[%d]", i), Problem: problemEnvName}
		}
	}
	if err := checkProcessNames("detect.process", d.Process); err != nil {
		return err
	}
	if err := checkEnvValues("detect.env_values", d.EnvValues); err != nil {
		return err
	}
	variant := len(d.Process) > 0 || len(d.EnvValues) > 0
	switch {
	case p.Extends == "" && variant:
		return &LoadError{Key: keyDetect, Problem: "process and env_values pick a file that extends another over its parent; this file is detected by env"}
	case p.Extends != "" && len(d.Env) > 0:
		return &LoadError{Key: "detect.env", Problem: "a file that extends another is detected through its parent, and takes process and env_values"}
	case p.Extends != "" && p.set[keyDetect] && !variant:
		return &LoadError{Key: keyDetect, Problem: "needs process or env_values, which pick this file over its parent"}
	}
	return nil
}

func checkEnvValues(key string, env map[string][]string) error {
	for _, name := range slices.Sorted(maps.Keys(env)) {
		switch values := env[name]; {
		case !envNameRE.MatchString(name):
			return &LoadError{Key: key, Problem: fmt.Sprintf("%q is %s", name, problemEnvName)}
		case len(values) == 0:
			return &LoadError{Key: key + "." + name, Problem: "needs at least one value"}
		case slices.Contains(values, ""):
			return &LoadError{Key: key + "." + name, Problem: "a value must not be empty"}
		}
	}
	return nil
}

func checkProcessNames(key string, names []string) error {
	for i, proc := range names {
		if proc == "" || strings.ContainsAny(proc, `/\`) {
			return &LoadError{Key: fmt.Sprintf("%s[%d]", key, i), Problem: "must be a process name with no directory"}
		}
	}
	return nil
}

func (o *OneShot) check() error {
	if err := checkEnvValues(keyOneShot+".env", o.Env); err != nil {
		return err
	}
	for i, arg := range o.Args {
		key := fmt.Sprintf("%s.args[%d]", keyOneShot, i)
		name, _, valued := strings.Cut(arg, "=")
		switch {
		case arg == "":
			return &LoadError{Key: key, Problem: problemNotEmpty}
		case valued && strings.Trim(name, "-") == "":
			return &LoadError{Key: key, Problem: "needs the option's name before ="}
		case strings.Trim(arg, "-") == "":
			return &LoadError{Key: key, Problem: "needs the option's name"}
		case valued && !strings.HasPrefix(arg, "-"):
			return &LoadError{Key: key, Problem: "holds =, so it names an option and starts with -"}
		}
	}
	return nil
}

func (p *Provider) checkOneShotProcess() error {
	if len(p.OneShot.Args) > 0 && len(p.Session.Process) == 0 {
		return &LoadError{Provider: p.Name, Key: keyOneShot + ".args", Problem: "needs session.process, the ancestors it reads"}
	}
	return nil
}

func (s *Session) check() error {
	if s.Env != "" && !envNameRE.MatchString(s.Env) {
		return &LoadError{Key: "session.env", Problem: problemEnvName}
	}
	if s.Stdin != "" && !stdinPathRE.MatchString(s.Stdin) {
		return &LoadError{Key: "session.stdin", Problem: problemStdinPath}
	}
	if s.HooksWithoutEnv && (s.Env == "" || s.Stdin == "") {
		return &LoadError{Key: "session.hooks_without_env", Problem: "needs session.env and session.stdin"}
	}
	if err := s.checkProcesses(); err != nil {
		return err
	}
	if s.Record != nil {
		return s.Record.check()
	}
	return nil
}

func (s *Session) checkProcesses() error {
	if err := checkProcessNames("session.process", s.Process); err != nil {
		return err
	}
	if len(s.ProcessShared) > 0 && len(s.Process) == 0 {
		return &LoadError{Key: "session.process_shared", Problem: "needs session.process"}
	}
	for i, arg := range s.ProcessShared {
		if arg == "" {
			return &LoadError{Key: fmt.Sprintf("session.process_shared[%d]", i), Problem: problemNotEmpty}
		}
	}
	return nil
}

func (r *Record) check() error {
	if r.DirEnv == "" && r.DirDefault == "" {
		return &LoadError{Key: "session.record", Problem: "needs dir_env or dir_default"}
	}
	if r.DirEnv != "" && !envNameRE.MatchString(r.DirEnv) {
		return &LoadError{Key: "session.record.dir_env", Problem: problemEnvName}
	}
	if r.Glob == "" {
		return &LoadError{Key: keyRecordGlob, Problem: problemRequired}
	}
	for key, path := range map[string]string{"parent": r.Parent, "reason": r.Reason} {
		if !stdinPathRE.MatchString(path) {
			return &LoadError{Key: "session.record." + key, Problem: "required, a JSON field path"}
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
			if le, ok := errors.AsType[*LoadError](err); ok {
				le.Key = key + "." + le.Key
			}
			return err
		}
		if seen[d.Name] {
			return &LoadError{Key: key + ".name", Problem: fmt.Sprintf("door %q appears twice", d.Name)}
		}
		seen[d.Name] = true
	}
	return nil
}

func (d *Door) check(set map[string]bool) error {
	if !nameRE.MatchString(d.Name) {
		return &LoadError{Key: keyName, Problem: "required, must match " + nameRE.String()}
	}
	keys, ok := doorKeys[d.Transport]
	if !ok {
		return &LoadError{Key: "transport", Problem: "must be http, exec, stdout or exit"}
	}
	if want := doorLayer[d.Transport]; d.Layer != want {
		return &LoadError{Key: "layer", Problem: fmt.Sprintf("a %s door is layer %d", d.Transport, want)}
	}
	for k := range set {
		if !slices.Contains(commonDoorKeys, k) && !slices.Contains(keys.required, k) && !slices.Contains(keys.optional, k) {
			return &LoadError{Key: k, Problem: fmt.Sprintf("not a key of the %s transport", d.Transport)}
		}
	}
	for _, k := range keys.required {
		if !set[k] {
			return &LoadError{Key: k, Problem: fmt.Sprintf("required for the %s transport", d.Transport)}
		}
	}
	if d.Asset != "" && (!fs.ValidPath(d.Asset) || d.Asset == ".") {
		return &LoadError{Key: "asset", Problem: "must be a relative path inside the providers folder"}
	}
	switch d.Transport {
	case TransportHTTP:
		return d.checkHTTP(set)
	case TransportExec:
		return d.checkExec()
	default:
		return d.checkLine(set)
	}
}

func (d *Door) checkHTTP(set map[string]bool) error {
	if d.URL == "" {
		return &LoadError{Key: keyURL, Problem: problemNotEmpty}
	}
	if d.Body == "" {
		return &LoadError{Key: "body", Problem: problemNotEmpty}
	}
	if d.Match.Provider != "" && !nameRE.MatchString(d.Match.Provider) {
		return &LoadError{Key: "match.provider", Problem: "must match " + nameRE.String()}
	}
	seen := map[string]string{}
	for _, h := range slices.Sorted(maps.Keys(d.Headers)) {
		if !headerRE.MatchString(h) {
			return &LoadError{Key: keyHeaders, Problem: fmt.Sprintf("%q is not a header name", h)}
		}
		// RFC 9110 section 5.1: names are case-insensitive, so two spellings
		// are one header whose value would depend on map order.
		canon := http.CanonicalHeaderKey(h)
		if other, ok := seen[canon]; ok {
			return &LoadError{Key: keyHeaders, Problem: fmt.Sprintf("%q and %q differ only in case and name one header", other, h)}
		}
		seen[canon] = h
	}
	if set[keyDedupeWindow] && d.DedupeWindow < minDedupeWindow {
		return &LoadError{Key: keyDedupeWindow, Problem: "must be at least 60s, the longest gap between two tries of one key"}
	}
	for i, status := range d.Gone {
		if status < 400 || status > 499 || status == 401 || status == 403 {
			return &LoadError{Key: fmt.Sprintf("gone[%d]", i), Problem: "must be a 4xx other than 401 and 403, which mean the door's credential"}
		}
	}
	return nil
}

func (d *Door) checkExec() error {
	if len(d.Argv) == 0 || d.Argv[0] == "" {
		return &LoadError{Key: "argv", Problem: "needs a program as its first argument"}
	}
	return nil
}

func (d *Door) checkLine(set map[string]bool) error {
	if set[keyHold] {
		if d.Hold <= 0 {
			return &LoadError{Key: keyHold, Problem: "must be a positive duration"}
		}
		if !set[keyIdle] || d.Idle == "" {
			return &LoadError{Key: keyHold, Problem: "needs idle, the output printed when the hold lapses"}
		}
	} else if set[keyIdle] {
		return &LoadError{Key: keyIdle, Problem: "needs hold"}
	}
	if d.EndExit < 0 || d.EndExit > 255 {
		return &LoadError{Key: keyEndExit, Problem: "must be an exit code from 0 to 255"}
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
		return &LoadError{Key: "hooks.lost_fix", Problem: "must be one line of text"}
	}
	if h.Version < 0 {
		return &LoadError{Key: "hooks.version", Problem: "must be a whole number, or 0 for no hook-file version"}
	}
	for _, r := range roles {
		if err := r.check.check(); err != nil {
			if le, ok := errors.AsType[*LoadError](err); ok {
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
		return &LoadError{Key: "take_over_every_start", Problem: "already covers every source; leave out source.take_over"}
	}
	if r.ContextLimit < 0 {
		return &LoadError{Key: "context_limit", Problem: "must be a byte count, or 0 for no limit"}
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
		return &LoadError{Key: "when", Problem: "required, the stdin values that mark the host's file-write tools"}
	}
	if r.ContextLimit < 0 {
		return &LoadError{Key: "context_limit", Problem: "must be a byte count, or 0 for no limit"}
	}
	if err := firstErr(r.checkRole(), r.Stdin.check(), checkOutput("outputs.context", r.Outputs.Context)); err != nil {
		return err
	}
	// The guard only informs, and only stdout at exit 0 carries context: a
	// non-zero exit is how a hook blocks or denies the call, exit 2 alone on
	// some hosts and any on others.
	switch o := r.Outputs.Context; {
	case o == nil:
		return &LoadError{Key: "outputs.context", Problem: problemRequired}
	case o.Exit != 0:
		return &LoadError{Key: "outputs.context.exit", Problem: "must be 0, since the guard never stops the write"}
	case o.Stream == StreamStderr:
		return &LoadError{Key: "outputs.context.stream", Problem: "must be stdout, the stream a host reads context from"}
	}
	return nil
}

func (s GuardStdin) check() error {
	if len(s.Paths) == 0 && s.Patch == "" {
		return &LoadError{Key: "stdin", Problem: "needs paths or patch, where the written files are"}
	}
	for i, p := range s.Paths {
		if !stdinPathRE.MatchString(p) {
			return &LoadError{Key: fmt.Sprintf("stdin.paths[%d]", i), Problem: problemStdinPath}
		}
	}
	if (s.Patch == "") != (s.Cwd == "") {
		return &LoadError{Key: "stdin.cwd", Problem: "goes with patch, the directory its relative paths are under"}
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
		return &LoadError{Key: "signal", Problem: "not an RE2 pattern"}
	}
	if re.SubexpIndex("line") < 0 {
		return &LoadError{Key: "signal", Problem: "needs a named group (?P<line>...)"}
	}
	r.signal = re
	return nil
}

func (r *Role) checkRole() error {
	if r.Event == "" {
		return &LoadError{Key: "event", Problem: "required, the host's event name"}
	}
	if r.Budget < 0 || r.Budget > DefaultBudget {
		return &LoadError{Key: "budget", Problem: "must be at most " + DefaultBudget.String() + ", the default budget"}
	}
	for path, values := range r.When {
		if !stdinPathRE.MatchString(path) {
			return &LoadError{Key: "when", Problem: fmt.Sprintf("%q is not a stdin field path", path)}
		}
		if len(values) == 0 {
			return &LoadError{Key: "when." + path, Problem: "needs at least one value"}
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
		return &LoadError{Key: "source.path", Problem: "required, a stdin field path"}
	}
	return nil
}

func checkPath(key, path string) error {
	if path != "" && !stdinPathRE.MatchString(path) {
		return &LoadError{Key: key, Problem: problemStdinPath}
	}
	return nil
}

func checkOutput(key string, o *Output) error {
	if o == nil {
		return nil
	}
	if o.Text == "" {
		return &LoadError{Key: key + ".text", Problem: problemRequired}
	}
	switch o.Stream {
	case "", StreamStdout, StreamStderr:
	default:
		return &LoadError{Key: key + ".stream", Problem: "must be stdout or stderr"}
	}
	if o.Exit < 0 || o.Exit > 255 {
		return &LoadError{Key: key + ".exit", Problem: "must be an exit code from 0 to 255"}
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
		p.Doors[i].applyDefaults(p.Name, doorSets[i])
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

func (d *Door) applyDefaults(provider string, set map[string]bool) {
	switch d.Transport {
	case TransportHTTP:
		if d.Match.Provider == "" {
			d.Match.Provider = provider
		}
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
