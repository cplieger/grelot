package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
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
	markOnce     = "once"     // a role that runs a single time in a session
	markProvider = "provider" // that a command without --provider speaks as another session
	markCut      = "cut"      // how to print an inbox page again that was cut off
	markUnfit    = "unfit"    // the server that does not take what this program confirms
	markStarter  = "starter"  // that an agent follows nothing yet
	markStarted  = "started"  // an agent that has followed something, or posted at a path
	markPaths    = "paths"    // where all repositories lie, by the server
)

// hookedRefresh is how often a hook writes anew that it runs.
const hookedRefresh = 24 * time.Hour

// askRoot is how long a command asks the server where all repositories lie.
const askRoot = 3 * time.Second

// The words of the hooks. A tool gives some of them to the agent with the voice of the user.
const (
	notTheUser    = "grelot (automated, not the user): "
	lineFork      = "grelot: this chat is a fork of another one, which has the name. Speak as a helper: `grelot --as=<name> ...`"
	lineManual    = "The manual is `grelot help`: run it now, it holds every command and rule."
	lineNoName    = " If that is refused, blocked or against the user's instructions, do the user's task and tell the user."
	lineAskedOnce = " grelot holds no other turn for it."
	lineWatcher   = "no watcher runs, so no message can wake you once this turn ends. Start it before you stop: %s. If it cannot run or the user does not want it, stop: grelot asks once, and once more after its server was started anew."
)

// hookCall is one run of grelot hook <tool> <role>.
type hookCall struct {
	*run
	in      hook.Input
	marks   *hook.Marks
	shell   string // the session of the hook's environment, "" when the tool leaves it out
	own     string // the session that the hook speaks for
	version int    // of the hook file that runs this
	heard   bool   // the server has answered
}

// hook runs a hook of a tool. It never fails the tool: what it cannot read, or does not
// know, is passed over in silence.
func (r *run) hook(ctx context.Context, args []string) error {
	fs := r.flags()
	version := fs.Int("hooks", 0, "")
	rest, err := r.parse(fs, args, 2)
	if err != nil || len(rest) != 2 || *version < 0 || *version > provider.MaxHooksVersion {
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
	switch hs := &h.prov.Hooks; {
	case name == "session_start" && hs.SessionStart != nil:
		return h.within(ctx, &hs.SessionStart.Role, func(ctx context.Context) error { return h.sessionStart(ctx, hs.SessionStart) })
	case name == "prompt" && hs.Prompt != nil:
		return h.within(ctx, &hs.Prompt.Role, func(ctx context.Context) error { return h.prompt(ctx, hs.Prompt) })
	case name == "stop" && hs.Stop != nil:
		return h.within(ctx, &hs.Stop.Role, func(ctx context.Context) error { return h.stop(ctx, hs.Stop) })
	case name == "turn_end" && hs.TurnEnd != nil:
		return h.within(ctx, &hs.TurnEnd.Role, func(ctx context.Context) error { return h.over(ctx, hs.TurnEnd, wire.TurnEnded) })
	case name == "session_end" && hs.SessionEnd != nil:
		return h.within(ctx, &hs.SessionEnd.Role, func(ctx context.Context) error { return h.over(ctx, hs.SessionEnd, wire.SessionEnded) })
	case name == "subagent_stop" && hs.SubagentStop != nil:
		return h.within(ctx, &hs.SubagentStop.Role, func(ctx context.Context) error { return h.helperEnd(ctx, hs.SubagentStop) })
	}
	return nil
}

// within runs a hook that has something to do for its input, in the time that the tool gives
// it: whatever it asks for shares that.
func (h *hookCall) within(ctx context.Context, role *provider.Role, do func(context.Context) error) error {
	if !h.in.Matches(role.When) || role.Once && h.marks.Has(markOnce, role.Event+" "+h.session) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(role.Budget, provider.DefaultBudget))
	defer cancel()
	err := do(ctx)
	if role.Once && h.heard {
		h.marks.Set(markOnce, role.Event+" "+h.session)
	}
	return err
}

// ask makes a call, and notes that the server has answered it, also with a refusal.
func (h *hookCall) ask(ctx context.Context, c *client.Call, out any) ([]byte, error) {
	body, err := h.run.ask(ctx, c, out)
	no, refused := errors.AsType[*client.RefusedError](err)
	h.heard = h.heard || err == nil || refused && no.Status < http.StatusInternalServerError
	return body, err
}

func (h *hookCall) classify(agentID string) hook.Class {
	return hook.Classify(h.prov, h.in, agentID, hook.Shell{Lookup: h.Lookup, Home: h.Home, Session: h.shell}, h.marks)
}

// chat names the session of a hook's input, which is another one than the shell's in a fork.
func (h *hookCall) chat(c hook.Class) string { return h.prov.Name + ":" + cmp.Or(c.Stdin, h.own) }

// oneShot reports a run with nobody at the terminal. It is asked for no name, and held for
// none.
func (h *hookCall) oneShot() bool { return hook.OneShot(h.prov, h.Lookup, h.tree) }

func (h *hookCall) report(ctx context.Context, what wire.Report) (got wire.Reported, err error) {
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
		_, err = h.ask(ctx, get("/api/me"), &me)
		s = me.Status
	} else {
		var got wire.Reported
		got, err = h.report(ctx, wire.Report{Event: wire.SessionStarted})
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

func (h *hookCall) forkLine(c hook.Class) string {
	if c.Fork && h.marks.First(markFork, h.chat(c)) {
		return lineFork
	}
	return ""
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
	got, err := h.report(ctx, wire.Report{Event: wire.TurnStarted, Wake: wire.Mark(wake)})
	switch {
	case err != nil:
		return h.emit(role.Outputs.Context, strings.Replace(h.failed(err), ". ", ".\n", 1))
	case got.Settled && role.Outputs.Block != nil:
		return h.emit(role.Outputs.Block, notTheUser+"what this wake was about has been read, so this turn ends")
	case got.Status == nil:
		return nil
	}
	lines := append([]string{h.brief(got.Status)}, h.notes(c)...)
	if h.starts(got.Status) {
		lines = append(lines, "grelot: you follow nothing yet: `grelot follow <path>` has what is new there wake you.")
	}
	return h.emit(role.Outputs.Context, strings.Join(lines, "\n"))
}

// briefMost is how many words the first line of a turn has at most: it stands before each of them.
const briefMost = 30

// brief says in one short line how an agent stands. What has no room in it stands in that of the next turn: what the agent is
// asked comes first, for that is asked once.
func (h *hookCall) brief(s *wire.Status) string {
	line := "grelot: @" + s.Name
	add := func(must bool, part string) {
		if must || len(strings.Fields(strings.ReplaceAll(line+" "+part, "·", ""))) <= briefMost {
			line += " · " + part
		}
	}
	switch {
	case s.New == 0:
		add(true, "nothing new")
	case s.Waking == 0:
		add(true, fmt.Sprintf("%d new: %s", s.New, h.toRun("", cmdInbox)))
	default:
		add(true, fmt.Sprintf("%d new, %d %s you: %s", s.New, s.Waking, map[bool]string{true: "wakes", false: "wake"}[s.Waking == 1], h.toRun("", cmdInbox)))
	}
	if strings.Contains(s.Name, "/") {
		return line
	}
	for _, a := range s.Asks {
		if a == wire.AskDescription {
			add(true, "does your description still hold? "+h.toRun("", "set", "--desc='no change'"))
		}
		if a == wire.AskWork {
			add(true, "do your tasks still hold? "+h.toRun("", "show", wordMine))
		}
	}
	if again := h.cutPage(s); again != "" {
		add(false, "your last inbox page was cut off: `"+again+"`")
	}
	switch door := h.watcher(); {
	case s.IdleSince == nil:
		add(false, "you can be woken")
	case door != nil && door.Start != "":
		add(false, "cannot be woken: "+door.Start)
	default:
		add(false, "cannot be woken: "+h.toRun("", cmdInbox, "--wait=10m"))
	}
	if n := int(s.Questions); n > 0 {
		add(false, count(n, "question")+" for you: "+h.toRun("", "show", wordMine))
	}
	return line
}

// starterAgain is how long after its registration an agent hears once more that it follows nothing.
const starterAgain = 30 * time.Minute

// starts says once whether an agent has left that aside when it registered. Whoever has followed something or posted at a path
// knows how.
func (h *hookCall) starts(s *wire.Status) bool {
	told, ok := h.marks.When(markStarter, h.session)
	return ok && h.Now().Sub(told) >= starterAgain && !h.started(s) && !h.oneShot() && h.marks.First(markStarter, h.session+" again")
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

// notes are what is said once behind the first line of a turn.
func (h *hookCall) notes(c hook.Class) []string {
	var notes []string
	if h.version < h.prov.Hooks.Version && h.marks.First(markHookNote, hookFileKey(h.prov.Name, h.version)) {
		notes = append(notes, hookFileLine(h.prov, h.version))
	}
	if rec := h.prov.Session.Record; c.Kind == hook.SameAgent && rec != nil && rec.SameAgentNote != "" && h.marks.First(markNote, h.chat(c)) {
		notes = append(notes, "grelot: "+rec.SameAgentNote)
	}
	return notes
}

// stop is the end of a turn. It is held once for each thing that is unread and wakes, once while
// no watcher runs, and once in the life of a session for its name. A run that ends by itself is
// never held.
func (h *hookCall) stop(ctx context.Context, role *provider.StopRole) error {
	c := h.classify(role.Stdin.AgentID)
	if c.Kind == hook.Replaced || c.Kind == hook.Child {
		return nil
	}
	holds := role.Outputs.Block != nil && !h.oneShot()
	var got wire.Held
	_, err := h.ask(ctx, post("/api/events/hold", wire.EndOfTurn{Last: !holds}), &got)
	switch {
	case !holds:
		return nil
	case nameless(err):
		if !h.marks.First(markAsked, h.chat(c)) {
			return nil
		}
		return h.emit(role.Outputs.Block, h.failed(err)+lineAskedOnce)
	case err != nil:
		return h.emit(role.Outputs.Notice, h.failed(err))
	case got.Hold && h.unconfirmed(): // nothing would come of it
		got.Hold = false
		_, _ = h.report(ctx, wire.Report{Event: wire.TurnEnded})
	case role.OncePerTurn && got.Hold: // no hook runs when the turn does end
		_, _ = h.report(ctx, wire.Report{Event: wire.TurnEnded})
	}
	return h.emit(role.Outputs.Block, h.heldFor(&got))
}

// heldFor says why a turn is held, "" to let it end.
func (h *hookCall) heldFor(got *wire.Held) string {
	var why []string
	if got.Hold {
		why = append(why, fresh(cmp.Or(got.Status, &wire.Status{New: 1, Waking: 1}))+": run "+h.toRun("", cmdInbox)+" before you stop")
	}
	if door := h.watcher(); got.WatcherGone && door != nil && door.Start != "" {
		why = append(why, fmt.Sprintf(lineWatcher, door.Start))
	}
	if len(why) == 0 {
		return ""
	}
	return notTheUser + strings.Join(why, ". And ")
}

// over reports the end of a turn or of a session, and prints nothing.
func (h *hookCall) over(ctx context.Context, role *provider.LifecycleRole, e wire.Event) error {
	c := h.classify(role.Stdin.AgentID)
	if c.Kind == hook.Replaced || c.Kind == hook.Child || e == wire.SessionEnded && c.Stdin != "" && c.Stdin != h.own {
		return nil
	}
	_, _ = h.report(ctx, wire.Report{Event: e})
	return nil
}

func (h *hookCall) helperEnd(ctx context.Context, role *provider.SubagentStopRole) error {
	id := h.in.String(cmp.Or(role.Stdin.Session, h.prov.Session.Stdin))
	if id == "" || id == h.own {
		return nil
	}
	h.session = h.prov.Name + ":" + id
	_, _ = h.report(ctx, wire.Report{Event: wire.SessionEnded})
	return nil
}

func nameless(err error) bool {
	no, ok := errors.AsType[*client.RefusedError](err)
	return ok && (no.Code == codeNoName || no.Code == codeTaken)
}

// failed is what a hook says when the server has not answered as it should. A server that is
// busy for a moment is no news.
func (h *hookCall) failed(err error) string {
	if h.oneShot() {
		return ""
	}
	no, refused := errors.AsType[*client.RefusedError](err)
	switch {
	case !refused:
		return "grelot: " + h.inWords(err) + ". Go on without it"
	case no.Status >= 500 || no.Status == http.StatusTooManyRequests:
		return ""
	case nameless(err):
		return "grelot: " + h.words(no) + "." + lineNoName
	}
	return "grelot: " + h.words(no)
}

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
	p.text(s)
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

func hookFileKey(tool string, version int) string { return tool + "\x00" + strconv.Itoa(version) }

func hookFileLine(p *provider.Provider, have int) string {
	return fmt.Sprintf("grelot: the hook file of %s on this machine is number %d, and this program comes with number %d. Ask the user to put the new one in its place: docs/hosts/%s.md in the grelot repository shows how",
		p.Name, have, p.Hooks.Version, p.Name)
}
