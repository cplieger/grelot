// Package provider reads provider files. A provider file describes one host
// as data: how its agent's shell is detected, where its session id lives, the
// doors that wake its sessions and how its hook events are spelled. No Go
// code names a host; every host fact is in its file.
package provider

import (
	"regexp"
	"time"
)

// Transport is how a door delivers a wake.
type Transport string

// The four transports. An http door runs in the server; the others run in the
// client's watcher.
const (
	TransportHTTP   Transport = "http"
	TransportExec   Transport = "exec"
	TransportStdout Transport = "stdout"
	TransportExit   Transport = "exit"
)

// Evidence says where a file's golden payloads come from.
type Evidence string

// The evidence levels.
const (
	EvidenceMeasured   Evidence = "measured"
	EvidenceDocumented Evidence = "documented"
	EvidenceUnverified Evidence = "unverified"
)

// Stream is the standard stream a hook output is written to.
type Stream string

// The output streams.
const (
	StreamStdout Stream = "stdout"
	StreamStderr Stream = "stderr"
)

// Provider is one decoded provider file. Load fills the defaults the schema
// names, so a zero field means the file left it out and the key has none.
type Provider struct {
	Hooks    Hooks `json:"hooks"`
	set      map[string]bool
	Name     string   `json:"name"`
	Extends  string   `json:"extends"`
	Evidence Evidence `json:"evidence"`
	Notes    string   `json:"notes"`
	Detect   Detect   `json:"detect"`
	Doors    []Door   `json:"doors"`
	OneShot  OneShot  `json:"one_shot"`
	Session  Session  `json:"session"`
	// OutputLimit is how many characters of a command's output the host shows its agent, 0
	// for grelot's own guess.
	OutputLimit int `json:"output_limit"`
}

// Detect identifies the host from the agent's shell environment.
type Detect struct {
	Env []string `json:"env"`
}

// OneShot tells a one-shot run, one prompt with no person at the terminal,
// from an interactive session. Each match is positive evidence only: no
// match means the run is not known to be one-shot.
type OneShot struct {
	// Env matches when any named variable of the hook's environment holds
	// one of its listed values.
	Env map[string][]string `json:"env"`
	// Args are the arguments that mark a session.process ancestor as a
	// one-shot run: an option (-p) matched whole; an option ending in "="
	// (--prompt=) as a prefix; an option with its value (--format=json) as
	// one argument or as the option followed by the value; and a word
	// (exec) as the subcommand, the first argument that is not an option,
	// when every option before it carries its value after "=".
	Args []string `json:"args"`
}

// Session says where the host keeps its session id.
type Session struct {
	Record  *Record  `json:"record"`
	Env     string   `json:"env"`
	Stdin   string   `json:"stdin"`
	Process []string `json:"process"`
	// HooksWithoutEnv says the host leaves Env out of hook processes, so a
	// hook acts as its Stdin session and ignores an Env value it inherited.
	// Without it, a hook with no Env is another host running this
	// provider's hook lines, and it writes nothing.
	HooksWithoutEnv bool `json:"hooks_without_env"`
}

// Record locates a session's own record in the host's state directory, read
// when a hook's stdin session differs from its environment's.
type Record struct {
	tmpl          *compiled
	DirEnv        string   `json:"dir_env"`
	DirDefault    string   `json:"dir_default"`
	Glob          string   `json:"glob"`
	Parent        string   `json:"parent"`
	Reason        string   `json:"reason"`
	SameAgentNote string   `json:"same_agent_note"`
	SameAgent     []string `json:"same_agent"`
}

// Door is one way to wake a session. Which keys beyond the common ones a door may carry
// depends on its transport (doorKeys).
type Door struct {
	tmpl         *doorTemplates
	Headers      map[string]string `json:"headers"`
	Match        Match             `json:"match"`
	Name         string            `json:"name"`
	Transport    Transport         `json:"transport"`
	Start        string            `json:"start"`
	Asset        string            `json:"asset"`
	Notes        string            `json:"notes"`
	URL          string            `json:"url"`
	Body         string            `json:"body"`
	Line         string            `json:"line"`
	Idle         string            `json:"idle"`
	End          string            `json:"end"`
	Gone         []int             `json:"gone"`
	Argv         []string          `json:"argv"`
	DedupeWindow time.Duration     `json:"dedupe_window"`
	Hold         time.Duration     `json:"hold"`
	EndExit      int               `json:"end_exit"`
}

// Match picks the identities an http door serves: those of Provider (the
// file's own name when left out) and, when Host is set, that host label.
type Match struct {
	Provider string `json:"provider"`
	Host     string `json:"host"`
}

// Hooks holds the hook roles a host offers. A role the file leaves out is nil.
type Hooks struct {
	SessionStart *SessionStartRole `json:"session_start"`
	Prompt       *PromptRole       `json:"prompt"`
	Stop         *StopRole         `json:"stop"`
	TurnEnd      *LifecycleRole    `json:"turn_end"`
	SessionEnd   *LifecycleRole    `json:"session_end"`
	SubagentStop *SubagentStopRole `json:"subagent_stop"`
	// LostFix is the person's fix, a verb phrase ("re-trust ..."), for
	// hooks the host stops running with no sign to the agent; "" for a
	// host that never loses them that way.
	LostFix string `json:"lost_fix"`
	// Version is the hook-file version the host's current hook file passes
	// as grelot hook --hooks=<n>, 0 to MaxHooksVersion; 0, the default,
	// asks for none.
	Version int `json:"version"`
}

// MaxHooksVersion is the highest hook-file version: a small count, so the
// notes grelot update prints read at most that many marks.
const MaxHooksVersion = 99

// DefaultBudget is how long a hook role waits on the server when its role
// sets no budget. A slow Windows host spends up to about 10 s starting the
// hook before grelot runs, so a shipped hook file's 30 s timeout holds this
// budget with margin and the hook prints its could-not-check line before
// the host kills it.
const DefaultBudget = 10 * time.Second

// Role holds the keys every hook role takes.
type Role struct {
	// When lets the role act only when each named stdin field holds one of
	// its listed values.
	When  map[string][]string `json:"when"`
	Event string              `json:"event"`
	// Budget bounds the role's lookups and request, set only when under
	// DefaultBudget.
	Budget time.Duration `json:"budget"`
}

// Stdin names the hook stdin paths grelot reads at every role.
type Stdin struct {
	AgentID string `json:"agent_id"`
}

// PromptStdin adds the prompt text's path, read only at the prompt role.
type PromptStdin struct {
	AgentID string `json:"agent_id"`
	Prompt  string `json:"prompt"`
}

// Output is how the host takes one output kind.
type Output struct {
	tmpl   *compiled
	Text   string `json:"text"`
	Stream Stream `json:"stream"`
	Exit   int    `json:"exit"`
}

// SessionStartRole is the session_start role.
type SessionStartRole struct {
	Source  *Source      `json:"source"`
	Stdin   Stdin        `json:"stdin"`
	Outputs StartOutputs `json:"outputs"`
	Role
	// ContextLimit is the most bytes of rendered context the host gives the
	// model whole, 0 for no limit; over it the start leaves the manual out.
	// Bytes never undercount a host that counts characters.
	ContextLimit int `json:"context_limit"`
}

// Source names the stdin path of what started a session, and which of its values mean that
// one goes on that has begun before.
type Source struct {
	Path   string   `json:"path"`
	GoesOn []string `json:"goes_on"`
}

// StartOutputs are the output kinds session_start can print.
type StartOutputs struct {
	Context *Output `json:"context"`
}

// PromptRole is the prompt role, at turn start.
type PromptRole struct {
	signal  *regexp.Regexp
	Outputs PromptOutputs `json:"outputs"`
	Stdin   PromptStdin   `json:"stdin"`
	// Signal is an RE2 pattern over the whole prompt whose group "line"
	// captures a signal line delivered inside a host's own wrapper.
	Signal string `json:"signal"`
	Role
}

// SignalPattern is Signal compiled at load, or nil when the file sets none.
func (r *PromptRole) SignalPattern() *regexp.Regexp { return r.signal }

// PromptOutputs are the output kinds the prompt role can print.
type PromptOutputs struct {
	Context *Output `json:"context"`
	Block   *Output `json:"block"`
}

// StopRole is the stop role, at turn end.
type StopRole struct {
	Outputs StopOutputs `json:"outputs"`
	Stdin   StopStdin   `json:"stdin"`
	Role
	// OncePerTurn says the host runs its stop hooks at most once per turn, so
	// the hold closes the turn whether or not it blocks.
	OncePerTurn bool `json:"once_per_turn"`
}

// StopStdin adds Active, the path of what the host says when it has gone on with this turn
// for a hook before. A turn is held only where that or OncePerTurn is known: it would never
// end otherwise.
type StopStdin struct {
	AgentID string `json:"agent_id"`
	Active  string `json:"active"`
}

// StopOutputs are the output kinds the stop role can print.
type StopOutputs struct {
	Block  *Output `json:"block"`
	Notice *Output `json:"notice"`
}

// LifecycleRole is turn_end or session_end: each reports to the server and
// prints nothing.
type LifecycleRole struct {
	Stdin Stdin `json:"stdin"`
	Role
}

// SubagentStopRole is subagent_stop: it reports the end of a session that a subagent has of
// its own, and prints nothing.
type SubagentStopRole struct {
	Stdin SubagentStdin `json:"stdin"`
	Role
}

// SubagentStdin adds Session, the path of the session the subagent's own
// shell carries, for a host whose subagent hooks name the parent's at
// session.stdin; session.stdin when empty.
type SubagentStdin struct {
	AgentID string `json:"agent_id"`
	Session string `json:"session"`
}

// has reports whether the file set the top-level key itself, which extends
// needs to tell an inherited key from one the file replaces.
func (p *Provider) has(key string) bool { return p.set[key] }
