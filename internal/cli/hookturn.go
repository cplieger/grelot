package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/hook"
	"github.com/cplieger/grelot/v2/internal/provider"
	"github.com/cplieger/grelot/v2/internal/transport"
)

// The marks the hooks keep, each keyed by a session.
const (
	// markDesc is when this client last sent a description.
	markDesc = "desc"
	// markReminder is the prompt line's last question whether it still holds.
	markReminder = "reminder"
	// markNote is the provider's note for a same-agent fork, shown once.
	markNote = "note"
	// markHookFile is a hook file version that ran here, and
	// markHookFileNote the one word about an old one.
	markHookFile     = "hookfile"
	markHookFileNote = "hookfilenote"
	// markTurn is the last turn start, markHeld the last turn end held.
	markTurn = "turn"
	markHeld = "held"
	// markAsked is the turn end that asked a session to register, once.
	markAsked = "asked"
	// markManual is the manual shown whole to a session.
	markManual = "manual"
)

const (
	// reminderAge is how old a description is before the prompt line asks
	// whether it still holds, and how often it asks again.
	reminderAge = time.Hour
	// turnLapse is the server's bound on a turn no hook reports the end of.
	turnLapse = 5 * time.Minute
)

const (
	lineRegisterTurn = "grelot: not registered. Run `grelot help`, then `grelot register`. If refused, blocked or against the user's instructions, finish the task and tell the user."
	lineRegisterHold = "grelot: not registered. Register now if you can: run `grelot help`, then `grelot register` as it says. " + lineRefused + "; " + lineAskedOnce
	lineAskedOnce    = "grelot will not hold this session for it again."
	lineStale        = "grelot (automated, not the user): signal %d is stale; its messages have been read, so this turn ends"
	lineHold         = "grelot (automated, not the user): %d unread, %d of them meant to wake you; run grelot inbox before you stop"
	lineDownHold     = "grelot (automated, not the user): your watcher has stopped, so no message can wake you once this turn ends. Start it again before you stop: %s. If it cannot run or the user does not want it, just stop: grelot will not hold a turn for it again until it has run."
)

// signalRE reads a fixed signal line; transport.SignalLine owns its form,
// and a match counts only when SignalLine prints it back the same.
var signalRE = regexp.MustCompile(`^\[grelot:([0-9]+)\] grelot \(automated, not the user\): ([0-9]+) new; run grelot inbox$`)

// descSent records that this session just said what it works on.
func (r *run) descSent() {
	if s, err := r.session(); err == nil {
		hook.NewMarks(r.ConfigDir, r.now).Set(markDesc, s)
	}
}

// chatKey keys a mark by the hook's own session, so a rewind and its
// parent keep their own turns.
func (h *hookCall) chatKey(c hook.Class) string {
	return h.prov.Name + ":" + cmp.Or(c.Stdin, h.session)
}

// prompt runs at turn start. It opens the turn and prints one line, or ends
// a turn whose signal is read already. A child prints only a fork's one
// line, once.
func (h *hookCall) prompt(ctx context.Context, role *provider.PromptRole) error {
	c := h.classify(role.Stdin.AgentID)
	out := role.Outputs.Context
	switch c.Kind {
	case hook.Replaced:
		return nil
	case hook.Child:
		if c.Fork {
			return h.emit(out, h.forkLine(c))
		}
		return nil
	case hook.SameAgent:
		// A same-agent session's turn runs as its parent's does, below.
	}
	key := h.onceKey(rolePrompt, c)
	if role.Once && h.marks.Has(hook.MarkOnce, key) {
		return nil
	}
	h.marks.Set(markTurn, h.chatKey(c))
	q := url.Values{"turn": {"begins"}}
	seq, isSignal := signalSeq(role, h.in.String(role.Stdin.Prompt))
	if isSignal {
		q.Set("signal", strconv.FormatUint(seq, 10))
	}
	me, _, err := h.whoAmI(ctx, role.Budget, q)
	refused := refusedAs(err)
	if err != nil && refused == "" {
		return h.emit(out, h.failText(err, role.Budget))
	}
	if role.Once {
		h.onPrint(hook.MarkOnce, key)
	}
	switch {
	case refused != "":
		return h.refusedTurn(out, refused, err)
	case me.Stale && role.Outputs.Block != nil:
		return h.emit(role.Outputs.Block, fmt.Sprintf(lineStale, seq))
	}
	return h.emit(out, h.turnText(c, me))
}

// refusedTurn is what a turn says to a session that is no awake agent: a
// one-shot session is told nothing.
func (h *hookCall) refusedTurn(out *provider.Output, refused string, err error) error {
	switch {
	case h.oneShot():
		return nil
	case refused == client.Asleep:
		return h.emit(out, "grelot: "+safe(err.Error()))
	}
	return h.emit(out, lineRegisterTurn)
}

// turnText is the turn's line, after the notes that are due.
func (h *hookCall) turnText(c hook.Class, me *client.Myself) string {
	var lines []string
	if note := h.hookFileNote(); note != "" {
		lines = append(lines, note)
	}
	if c.Kind == hook.SameAgent {
		if note := h.sameAgentNote(c); note != "" {
			lines = append(lines, note)
		}
	}
	return strings.Join(append(lines, h.turnLine(me)), "\n")
}

// refusedAs is the code of a refusal that means "not an awake agent", ""
// for anything else.
func refusedAs(err error) string {
	if ae, ok := errors.AsType[*client.APIError](err); ok && (ae.Code == client.NotRegistered || ae.Code == client.Asleep) {
		return ae.Code
	}
	return ""
}

// sameAgentNote is the provider's note for a same-agent fork, the first
// time a prompt of the fork asks.
func (h *hookCall) sameAgentNote(c hook.Class) string {
	rec := h.prov.Session.Record
	if rec == nil || rec.SameAgentNote == "" {
		return ""
	}
	key := h.chatKey(c)
	if h.marks.Has(markNote, key) {
		return ""
	}
	h.onPrint(markNote, key)
	return "grelot: " + safe(rec.SameAgentNote)
}

// signalSeq is the number of the fixed signal line prompt carries: the
// whole prompt, or the pattern's line group where the provider spells one.
func signalSeq(role *provider.PromptRole, prompt string) (uint64, bool) {
	text := prompt
	if re := role.SignalPattern(); re != nil {
		m := re.FindStringSubmatch(prompt)
		if m == nil {
			return 0, false
		}
		text = m[re.SubexpIndex("line")]
	}
	m := signalRE.FindStringSubmatch(text)
	if m == nil {
		return 0, false
	}
	seq, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil || seq == 0 {
		return 0, false
	}
	n, err := strconv.Atoi(m[2])
	if err != nil || transport.SignalLine(seq, n) != text {
		return 0, false
	}
	return seq, true
}

// turnLine is the one line every turn starts with. It names no other agent
// and stays under 30 words: the start line is the only part a provider sets.
func (h *hookCall) turnLine(me *client.Myself) string {
	age := h.descAge(me)
	parts := []string{"grelot: @" + safe(me.You.Name), fmt.Sprintf("%d unread", me.You.Unread), "desc set " + ago(age) + " ago"}
	if age > reminderAge && h.reminderDue() {
		parts = append(parts, "still true? `grelot set --desc` if not")
	}
	if start := client.FirstStart(h.prov); start != "" && !me.You.Watched {
		parts = append(parts, "wake: down, start: "+safe(start))
	}
	return strings.Join(append(parts, "grelot help"), " · ")
}

// descAge is the description's age: from the later of the registration and
// the last description this client sent for its session.
func (h *hookCall) descAge(me *client.Myself) time.Duration {
	since := me.Agent.Since
	if t, ok := h.marks.When(markDesc, h.hookSession); ok && t.After(since) {
		since = t
	}
	if since.IsZero() {
		return 0
	}
	return max(0, h.now().Sub(since))
}

func (h *hookCall) reminderDue() bool {
	if t, ok := h.marks.When(markReminder, h.hookSession); ok && h.now().Sub(t) < reminderAge {
		return false
	}
	h.onPrint(markReminder, h.hookSession)
	return true
}

// ago is d in whole minutes under an hour, hours under two days, else days.
func ago(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%d min", max(0, int(d.Minutes())))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d d", int(d.Hours()/24))
}

// stop runs at turn end and holds the turn once: for messages meant to wake
// the agent, for a watcher that has stopped, or, once in a session's life,
// to register; never a one-shot run. A second stop in one turn only reports
// its end.
func (h *hookCall) stop(ctx context.Context, role *provider.StopRole) error {
	c := h.classify(role.Stdin.AgentID)
	if c.Kind == hook.Replaced || c.Kind == hook.Child {
		return nil
	}
	key := h.onceKey(roleStop, c)
	if role.Once && h.marks.Has(hook.MarkOnce, key) {
		return nil
	}
	again := h.heldThisTurn(c)
	rest, err := h.turnEnds(ctx, role.Budget, again)
	if again {
		return nil
	}
	text, block := "", false
	switch refused := refusedAs(err); {
	case err == nil:
		text = h.restText(rest)
		block = text != ""
	case refused == "":
		return h.emit(role.Outputs.Notice, h.failText(err, role.Budget))
	case !h.oneShot() && !h.marks.Has(markAsked, h.chatKey(c)+"\x00"+refused):
		h.onPrint(markAsked, h.chatKey(c)+"\x00"+refused)
		text, block = lineRegisterHold, true
		if refused == client.Asleep {
			text = "grelot: " + safe(err.Error()) + ". " + lineAskedOnce
		}
	}
	if role.Once {
		h.onPrint(hook.MarkOnce, key)
	}
	if !block {
		return nil
	}
	h.marks.Set(markHeld, h.chatKey(c))
	return h.emit(role.Outputs.Block, text)
}

// turnEnds reports the end of a turn; again says that it was held already.
func (h *hookCall) turnEnds(ctx context.Context, budget time.Duration, again bool) (*client.Rest, error) {
	api, err := h.client()
	if err != nil {
		return nil, err
	}
	ctx, cancel := budgetCtx(ctx, budget)
	defer cancel()
	var rest client.Rest
	_, err = api.Do(ctx, &client.Request{Method: http.MethodPost, Path: "/api/box/turn-ends", Query: url.Values{"again": {strconv.FormatBool(again)}}, Once: true}, &rest)
	return &rest, err
}

// sessionEnds has the session's watcher end with it. A session end reported
// from another session than the hook's own, a rewind for example, ends
// nothing.
func (h *hookCall) sessionEnds(ctx context.Context, budget time.Duration) {
	c := h.classify("")
	if c.Kind == hook.Replaced || c.Kind == hook.Child || c.Stdin != "" && c.Stdin != h.own {
		return
	}
	api, err := h.client()
	if err != nil {
		return
	}
	ctx, cancel := budgetCtx(ctx, budget)
	defer cancel()
	_, _ = api.Do(ctx, &client.Request{Method: http.MethodPost, Path: "/api/agent/session-ends", Once: true}, nil)
}

// restText is what speaks against the end of the turn, "" for nothing. A
// host that polls its watcher may work between two polls for longer than the
// server waits, so there only a watcher that is down for good counts.
func (h *hookCall) restText(rest *client.Rest) string {
	d := client.FirstWatcher(h.prov)
	stopped := d != nil && d.Start != "" && (!rest.You.Watched || rest.WatcherStopped && d.Hold == 0)
	switch {
	case h.oneShot(): // its last words are its answer
	case rest.You.Wakes > 0 && rest.Fresh:
		text := fmt.Sprintf(lineHold, rest.You.Unread, rest.You.Wakes)
		if stopped {
			text += " · wake: down, start: " + safe(d.Start)
		}
		return text
	case stopped && rest.WatcherStopped:
		return fmt.Sprintf(lineDownHold, safe(d.Start))
	}
	return ""
}

// heldThisTurn reports a stop already held since the last turn start.
func (h *hookCall) heldThisTurn(c hook.Class) bool {
	held, ok := h.marks.When(markHeld, h.chatKey(c))
	if !ok {
		return false
	}
	if turn, ok := h.marks.When(markTurn, h.chatKey(c)); ok {
		return !held.Before(turn)
	}
	return h.now().Sub(held) < turnLapse
}

func budgetCtx(ctx context.Context, budget time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, cmp.Or(budget, provider.DefaultBudget))
}
