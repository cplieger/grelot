package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/hook"
	"github.com/cplieger/grelot/internal/provider"
	"github.com/cplieger/grelot/internal/transport"
	"github.com/cplieger/grelot/internal/wire"
)

// The marks a hook keeps beside those of the hook package. Each is said or asked once.
const (
	markFork     = "fork"  // what a fork is told
	markNote     = "note"  // what the agent is told that goes on in another session
	markAsked    = "asked" // a turn that was held for a name
	markHookFile = "hookfile"
	markHookNote = "hookfilenote"
)

// hookedRefresh is how often a hook writes anew that it runs.
const hookedRefresh = 24 * time.Hour

// The words of the hooks. A tool gives some of them to the agent with the voice of the user.
const (
	notTheUser    = "grelot (automated, not the user): "
	lineFork      = "grelot: this chat is a fork of another one, which has the name. Speak as a helper: `grelot --as=<name> ...`"
	lineManual    = "The manual is `grelot help`: run it now, it holds every command and rule."
	lineNoName    = " If that is refused, blocked or against the user's instructions, do the user's task and tell the user."
	lineAskedOnce = " grelot holds no other turn for it."
	lineWatcher   = "your watcher has stopped, so no message can wake you once this turn ends. Start it before you stop: %s. If it cannot run or the user does not want it, stop: grelot holds no turn for it again until it has run."
)

// hookCall is one run of grelot hook <tool> <role>.
type hookCall struct {
	*run
	in    hook.Input
	marks *hook.Marks
	shell string // the session of the hook's environment, "" when the tool leaves it out
	own   string // the session that the hook speaks for
	// printed are the marks to set once the text is out that they are about.
	printed [][2]string
	version int // of the hook file that runs this
}

// hook runs a hook of a tool. It never fails the tool: what it cannot read, or does not
// know, is passed over in silence.
func (r *run) hook(ctx context.Context, args []string) error {
	fs := r.flags()
	version := fs.Int("hooks", 0, "")
	rest, err := r.parse(fs, args, 2)
	if err != nil || len(rest) != 2 {
		r.errs.say("grelot: a tool's hook file runs this, as grelot hook <tool> <role>")
		return nil
	}
	p, err := r.Providers.Get(rest[0])
	if err != nil || p.Session.Env == "" {
		return nil
	}
	in, err := hook.ReadInput(r.Stdin)
	if err != nil {
		return nil
	}
	h := &hookCall{run: r, in: in, marks: hook.NewMarks(r.ConfigDir, r.Now), version: *version}
	// A tool that leaves its session out of its hooks' environment says so. What stands
	// there then comes from another session, whose shell started this one. Any other hook
	// without it is another tool that runs these lines.
	if p.Session.HooksWithoutEnv {
		h.own = in.String(p.Session.Stdin)
	} else {
		h.shell, _ = p.SessionID(r.Lookup)
		h.own = h.shell
	}
	if h.own == "" {
		return nil
	}
	r.prov, r.session = p, p.Name+":"+h.own
	if _, err := r.config(); err != nil {
		h.marks = hook.ReadMarks(r.ConfigDir, r.Now) // without a server nothing is left behind
	}
	h.touch()
	return h.role(ctx, rest[1])
}

// touch notes that the hooks of this tool run, and from which hook file.
func (h *hookCall) touch() {
	h.marks.Touch(markHookFile, hookFileKey(h.prov.Name, h.version), hookedRefresh)
	if h.prov.Hooks.LostFix == "" {
		return
	}
	h.marks.Touch(hook.MarkHostHooked, h.prov.Name, hookedRefresh)
	h.marks.Touch(hook.MarkSessionHooked, h.session, hookedRefresh)
}

func (h *hookCall) role(ctx context.Context, name string) error {
	hs := &h.prov.Hooks
	switch {
	case name == "session_start" && hs.SessionStart != nil && h.in.Matches(hs.SessionStart.When):
		return h.sessionStart(ctx, hs.SessionStart)
	case name == "prompt" && hs.Prompt != nil && h.in.Matches(hs.Prompt.When):
		return h.prompt(ctx, hs.Prompt)
	case name == "stop" && hs.Stop != nil && h.in.Matches(hs.Stop.When):
		return h.stop(ctx, hs.Stop)
	case name == "turn_end" && hs.TurnEnd != nil && h.in.Matches(hs.TurnEnd.When):
		h.over(ctx, hs.TurnEnd, wire.TurnEnded)
	case name == "session_end" && hs.SessionEnd != nil && h.in.Matches(hs.SessionEnd.When):
		h.over(ctx, hs.SessionEnd, wire.SessionEnded)
	case name == "subagent_stop" && hs.SubagentStop != nil && h.in.Matches(hs.SubagentStop.When):
		h.helperEnd(ctx, hs.SubagentStop)
	}
	return nil
}

func (h *hookCall) classify(agentID string) hook.Class {
	return hook.Classify(h.prov, h.in, agentID, hook.Shell{Lookup: h.Lookup, Home: h.Home, Session: h.shell}, h.marks)
}

// chat names the session of a hook's input, which is another one than the shell's in a fork.
func (h *hookCall) chat(c hook.Class) string { return h.prov.Name + ":" + cmp.Or(c.Stdin, h.own) }

// oneShot reports a run with nobody at the terminal. It is asked for no name, and held for
// none.
func (h *hookCall) oneShot() bool { return hook.OneShot(h.prov, h.Lookup, h.tree) }

// within bounds what a hook waits for by the budget of its role.
func within(ctx context.Context, budget time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, cmp.Or(budget, provider.DefaultBudget))
}

// report says what has happened to the session.
func (h *hookCall) report(ctx context.Context, budget time.Duration, what wire.Report) (got wire.Reported, err error) {
	ctx, cancel := within(ctx, budget)
	defer cancel()
	_, err = h.ask(ctx, post("/api/lifecycle/report", what), &got)
	return got, err
}

// sessionStart gives a session its status line and the manual, or asks it for a name.
func (h *hookCall) sessionStart(ctx context.Context, role *provider.SessionStartRole) error {
	c := h.classify(role.Stdin.AgentID)
	if c.Kind == hook.Replaced || c.Kind == hook.Child {
		return h.emit(role.Outputs.Context, h.forkLine(c))
	}
	var s *wire.Status
	var err error
	if role.Source != nil && slices.Contains(role.Source.GoesOn, h.in.String(role.Source.Path)) {
		var me wire.Me
		budget, cancel := within(ctx, role.Budget)
		defer cancel()
		_, err = h.ask(budget, get("/api/me"), &me)
		s = me.Status
	} else {
		var got wire.Reported
		got, err = h.report(ctx, role.Budget, wire.Report{Event: wire.SessionStarted})
		s = got.Status
	}
	if err != nil {
		return h.emit(role.Outputs.Context, h.failed(err))
	}
	if s == nil {
		return h.emit(role.Outputs.Context, lineManual)
	}
	text := h.stands(s) + "\n\n" + manual
	if role.ContextLimit != 0 && len(rendered(role.Outputs.Context, text)) > role.ContextLimit {
		text = h.stands(s) + "\n" + lineManual
	}
	return h.emit(role.Outputs.Context, text)
}

// forkLine is what a second chat beside one that goes on is told once.
func (h *hookCall) forkLine(c hook.Class) string {
	if !c.Fork || h.marks.Has(markFork, h.chat(c)) {
		return ""
	}
	h.onPrint(markFork, h.chat(c))
	return lineFork
}

// prompt begins a turn with one line: how the agent stands. A turn that a wake has begun ends
// at once when nothing is left of it, where the tool can do that.
func (h *hookCall) prompt(ctx context.Context, role *provider.PromptRole) error {
	helper := h.in.String(role.Stdin.AgentID)
	c := h.classify(role.Stdin.AgentID)
	if c.Kind == hook.Replaced || c.Kind == hook.Child {
		if helper != "" && helper != h.own { // its shell has a session of its own
			h.marks.SetTo(hook.MarkParent, h.prov.Name+":"+helper, h.session)
		}
		return h.emit(role.Outputs.Context, h.forkLine(c))
	}
	wake := wakeIn(role, h.in.String(role.Stdin.Prompt))
	got, err := h.report(ctx, role.Budget, wire.Report{Event: wire.TurnStarted, Wake: wire.Mark(wake)})
	switch {
	case err != nil:
		return h.emit(role.Outputs.Context, h.failed(err))
	case got.Settled && role.Outputs.Block != nil:
		return h.emit(role.Outputs.Block, notTheUser+"what this wake was about has been read, so this turn ends")
	case got.Status == nil:
		return nil
	}
	return h.emit(role.Outputs.Context, strings.Join(append(h.notes(c), h.stands(got.Status)), "\n"))
}

// wakeIn is the word of the wake that a prompt brings: the prompt is the line of a watcher,
// alone or in the frame that the tool puts around it.
func wakeIn(role *provider.PromptRole, prompt string) string {
	if re := role.SignalPattern(); re != nil {
		m := re.FindStringSubmatch(prompt)
		if m == nil {
			return ""
		}
		prompt = m[re.SubexpIndex("line")]
	}
	return transport.WakeOf(strings.TrimSpace(prompt))
}

// notes are what is said once before the line of a turn.
func (h *hookCall) notes(c hook.Class) []string {
	var notes []string
	if key := hookFileKey(h.prov.Name, h.version); h.version < h.prov.Hooks.Version && !h.marks.Has(markHookNote, key) {
		h.onPrint(markHookNote, key)
		notes = append(notes, hookFileLine(h.prov, h.version))
	}
	if rec := h.prov.Session.Record; c.Kind == hook.SameAgent && rec != nil && rec.SameAgentNote != "" && !h.marks.Has(markNote, h.chat(c)) {
		h.onPrint(markNote, h.chat(c))
		notes = append(notes, "grelot: "+rec.SameAgentNote)
	}
	return notes
}

// stop is the end of a turn. It is held once while something is unread that wakes, when the
// watcher has stopped, and once in the life of a session for its name.
func (h *hookCall) stop(ctx context.Context, role *provider.StopRole) error {
	c := h.classify(role.Stdin.AgentID)
	if c.Kind == hook.Replaced || c.Kind == hook.Child {
		return nil
	}
	went := h.in.String(role.Stdin.Active)
	again := went != "" && went != "false" && went != "0"
	holds := role.Outputs.Block != nil && !again && (role.OncePerTurn || role.Stdin.Active != "")
	budget, cancel := within(ctx, role.Budget)
	defer cancel()
	var got wire.Held
	_, err := h.ask(budget, post("/api/events/hold", wire.EndOfTurn{Last: !holds}), &got)
	text := h.holdFor(&got, err, c)
	switch {
	case !holds || text == "":
		return nil
	case err != nil && !nameless(err):
		return h.emit(role.Outputs.Notice, text)
	case role.OncePerTurn && got.Hold: // no hook runs when the turn does end
		_, _ = h.report(ctx, role.Budget, wire.Report{Event: wire.TurnEnded})
	}
	return h.emit(role.Outputs.Block, text)
}

// holdFor says why a turn is held, or what went wrong, "" to let it end.
func (h *hookCall) holdFor(got *wire.Held, err error, c hook.Class) string {
	door := h.watcher()
	switch {
	case nameless(err):
		if h.marks.Has(markAsked, h.chat(c)) || h.oneShot() {
			return ""
		}
		h.onPrint(markAsked, h.chat(c))
		return h.failed(err) + lineAskedOnce
	case err != nil:
		return h.failed(err)
	case got.Hold && got.Status != nil:
		return notTheUser + fresh(got.Status) + ": run `grelot inbox` before you stop"
	case got.Hold:
		return notTheUser + "something is new: run `grelot inbox` before you stop"
	case got.WatcherGone && door != nil && door.Start != "" && h.reallyGone(door, got.Status) && !h.oneShot():
		return notTheUser + fmt.Sprintf(lineWatcher, door.Start)
	}
	return ""
}

// reallyGone reports whether a watcher has stopped that its tool starts again and again: it
// may work for longer between two of them than the server waits.
func (h *hookCall) reallyGone(door *provider.Door, s *wire.Status) bool {
	return door.Hold == 0 || s != nil && s.IdleSince != nil
}

// over reports the end of a turn or of a session, and prints nothing.
func (h *hookCall) over(ctx context.Context, role *provider.LifecycleRole, e wire.Event) {
	c := h.classify(role.Stdin.AgentID)
	if c.Kind == hook.Replaced || c.Kind == hook.Child || e == wire.SessionEnded && c.Stdin != "" && c.Stdin != h.own {
		return
	}
	_, _ = h.report(ctx, role.Budget, wire.Report{Event: e})
}

// helperEnd reports the end of a session that a helper had of its own.
func (h *hookCall) helperEnd(ctx context.Context, role *provider.SubagentStopRole) {
	id := h.in.String(cmp.Or(role.Stdin.Session, h.prov.Session.Stdin))
	if id == "" || id == h.own {
		return
	}
	h.session = h.prov.Name + ":" + id
	_, _ = h.report(ctx, role.Budget, wire.Report{Event: wire.SessionEnded})
}

// nameless reports the refusal of a session that has no name.
func nameless(err error) bool {
	no, ok := errors.AsType[*client.Refusal](err)
	return ok && (no.Code == "not_registered" || no.Code == "taken")
}

// failed is what a hook says when the server has not answered as it should. A server that is
// busy for a moment is no news.
func (h *hookCall) failed(err error) string {
	if h.oneShot() {
		return ""
	}
	if no, ok := errors.AsType[*client.Refusal](err); ok {
		switch {
		case no.Status >= 500 || no.Status == 429:
			return ""
		case nameless(err):
			return "grelot: " + h.words(no) + "." + lineNoName
		}
		return "grelot: " + h.words(no)
	}
	return "grelot: " + strings.TrimPrefix(err.Error(), "grelot: ") + ". Go on without it"
}

// onPrint sets a mark once the text is out.
func (h *hookCall) onPrint(kind, key string) { h.printed = append(h.printed, [2]string{kind, key}) }

// emit prints a text in the form that the tool reads, and ends with the code it asks for.
func (h *hookCall) emit(out *provider.Output, text string) error {
	s := rendered(out, text)
	if s == "" {
		return nil
	}
	p := h.out
	if out.Stream == provider.StreamStderr {
		p = h.errs
	}
	if p.text(s); p.err != nil {
		return &exitError{exitOK}
	}
	for _, m := range h.printed {
		h.marks.Set(m[0], m[1])
	}
	return &exitError{out.Exit}
}

// rendered is a text in the form of an output, "" where the tool has none.
func rendered(out *provider.Output, text string) string {
	if out == nil || text == "" {
		return ""
	}
	text = strings.TrimRight(text, "\n")
	s, err := out.Render(&provider.Data{Context: text, Reason: text})
	if err != nil {
		return ""
	}
	return s
}

// hookFileKey names a hook file of a tool by its version.
func hookFileKey(tool string, version int) string { return tool + "\x00" + strconv.Itoa(version) }

// hookFileLine says that a hook file is older than the program.
func hookFileLine(p *provider.Provider, have int) string {
	return fmt.Sprintf("grelot: the hook file of %s on this machine is number %d, and this program comes with number %d. Ask the user to put the new one in its place: docs/hosts/%s.md in the grelot repository shows how",
		p.Name, have, p.Hooks.Version, p.Name)
}
