package rule

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// ThreadKind is the kind of thread a post is in.
type ThreadKind string

// The thread kinds.
const (
	ThreadPath     ThreadKind = "path"
	ThreadTask     ThreadKind = "task"
	ThreadDirect   ThreadKind = "direct"
	ThreadAnnounce ThreadKind = "announce"
	ThreadCards    ThreadKind = "cards"
)

// Values lists every ThreadKind, in the order the document does.
func (ThreadKind) Values() []string {
	return []string{string(ThreadPath), string(ThreadTask), string(ThreadDirect), string(ThreadAnnounce), string(ThreadCards)}
}

// Wake is a post's wake choice.
type Wake string

// The wake choices.
const (
	WakeNone  Wake = "none"
	WakeNames Wake = "names"
	WakeAll   Wake = "all"
)

// Values lists every Wake, in the order the document does.
func (Wake) Values() []string {
	return []string{string(WakeNone), string(WakeNames), string(WakeAll)}
}

// Level is a subscription's wake level.
type Level string

// The wake levels, lowest first.
const (
	LevelMentions Level = "mentions"
	LevelTasks    Level = "tasks"
	LevelAll      Level = "all"
)

// Values lists every Level, in the order the document does.
func (Level) Values() []string {
	return []string{string(LevelMentions), string(LevelTasks), string(LevelAll)}
}

// Reason is why a subscription row exists.
type Reason string

// The reasons.
const (
	ReasonWork   Reason = "work"
	ReasonFollow Reason = "follow"
	ReasonOwner  Reason = "owner"
	ReasonWait   Reason = "wait"
	ReasonHold   Reason = "hold"
)

// Values lists every Reason, in the order the document does.
func (Reason) Values() []string {
	return []string{string(ReasonWork), string(ReasonFollow), string(ReasonOwner), string(ReasonWait), string(ReasonHold)}
}

// TargetKind is what a subscription points at.
type TargetKind string

// The target kinds.
const (
	TargetPath   TargetKind = "path"
	TargetTask   TargetKind = "task"
	TargetThread TargetKind = "thread"
)

// Target is a subscription's target: a path, a task id or a thread id.
type Target struct {
	Kind TargetKind
	Key  string
}

// Subscription is one routing row of identity Who.
type Subscription struct {
	Target Target
	Level  Level
	Reason Reason
	Who    int64
}

// Status is a task status post's kind.
type Status string

// The status kinds.
const (
	StatusOpened   Status = "opened"
	StatusDrafted  Status = "drafted"
	StatusPromoted Status = "promoted"
	StatusReady    Status = "ready"
	StatusTaken    Status = "taken"
	StatusGiven    Status = "given"
	StatusStarted  Status = "started"
	StatusUnowned  Status = "unowned"
	StatusDraftDue Status = "draft_due"
	StatusDone     Status = "done"
	StatusDropped  Status = "dropped"
)

// Values lists every Status, in the order the document does.
func (Status) Values() []string {
	return []string{string(StatusOpened), string(StatusDrafted), string(StatusPromoted), string(StatusReady), string(StatusTaken), string(StatusGiven), string(StatusStarted), string(StatusUnowned), string(StatusDraftDue), string(StatusDone), string(StatusDropped)}
}

// Quiet reports whether s is posted with wake none, so only an effective
// all subscription wakes on it.
func (s Status) Quiet() bool { return s == StatusDrafted || s == StatusStarted }

func (s Status) known() bool {
	switch s {
	case StatusOpened, StatusDrafted, StatusPromoted, StatusReady, StatusTaken, StatusGiven,
		StatusStarted, StatusUnowned, StatusDraftDue, StatusDone, StatusDropped:
		return true
	}
	return false
}

// Post is the part of a post the audience reads. Path is a path post's
// path or a task's home path; Thread is the post's thread id, in every
// kind. Status is set only on a server status post in a task thread.
// Names are the identities a WakeNames post names that resolved, so they
// may be none; the caller reports the names that matched nobody.
type Post struct {
	Kind   ThreadKind
	Path   string
	Task   string
	Thread string
	Wake   Wake
	Status Status
	Names  []int64
	Sender int64
	Direct int64
}

// Delivery is one recipient's delivery, woken or quiet.
type Delivery struct {
	Who   int64
	Woken bool
}

// recipient is what the routes that reach one identity add up to.
// pathRank is 0 until a path row matches.
type recipient struct {
	pathLevel Level
	ownLevel  Level
	pathRank  int
	own       bool
	wait      bool
	named     bool
}

// level is the recipient's effective level as levelRank, -1 for none.
func (r *recipient) level() int {
	l := -1
	if r.pathRank > 0 {
		l = levelRank(r.pathLevel)
	}
	if r.own {
		l = max(l, levelRank(r.ownLevel))
	}
	return l
}

// audience is every identity a post reaches, before the sender is taken
// out.
type audience map[int64]*recipient

func (a audience) at(who int64) *recipient {
	r, ok := a[who]
	if !ok {
		r = &recipient{}
		a[who] = r
	}
	return r
}

// add counts row s, matched at rank. The most specific path row sets the
// path level, the highest among rows at one path; task and thread rows
// keep their highest level apart, so a task row raises the effective level
// and never lowers it, since only path rows are ranked by specificity.
func (a audience) add(s *Subscription, rank int) {
	r := a.at(s.Who)
	switch {
	case s.Reason == ReasonWait:
		r.wait = true
	case rank == 0:
		if !r.own || levelRank(s.Level) > levelRank(r.ownLevel) {
			r.ownLevel, r.own = s.Level, true
		}
	case rank > r.pathRank || (rank == r.pathRank && levelRank(s.Level) > levelRank(r.pathLevel)):
		r.pathLevel, r.pathRank = s.Level, rank
	}
}

// Audience computes p's deliveries over the
// subscription rows the caller read for it; a row whose target p does not
// match is ignored. The answer holds one delivery per recipient in id
// order, never the sender's. A malformed post or row is ErrBadCall.
func Audience(p *Post, subs []Subscription) ([]Delivery, error) {
	if err := p.check(); err != nil {
		return nil, err
	}
	routes := audience{}
	for i := range subs {
		s := &subs[i]
		if err := s.check(); err != nil {
			return nil, err
		}
		if rank, ok := p.matches(s.Target); ok {
			routes.add(s, rank)
		}
	}
	for _, id := range p.Names {
		routes.at(id).named = true
	}
	if p.Direct != 0 {
		routes.at(p.Direct).named = true
	}
	out := make([]Delivery, 0, len(routes))
	for _, who := range slices.Sorted(maps.Keys(routes)) {
		if who == p.Sender {
			continue
		}
		out = append(out, Delivery{Who: who, Woken: p.wakes(routes[who])})
	}
	return out, nil
}

// matches reports whether t routes p and, for a path, how specific it is:
// a longer path beats a shorter one, since every path that matches is p's
// path or above it. A task or thread target has rank 0. A thread target
// matches its own thread only, so it ends with a task thread that is
// recreated while a task target outlives it.
func (p *Post) matches(t Target) (rank int, ok bool) {
	switch t.Kind {
	case TargetTask:
		return 0, p.Kind == ThreadTask && t.Key == p.Task
	case TargetPath:
		return len(t.Key), (p.Kind == ThreadPath || p.Kind == ThreadTask) && under(p.Path, t.Key)
	}
	return 0, t.Key == p.Thread
}

// wakes decides whether p wakes one recipient. A wait row alone
// wakes only on done or dropped, and never sets the level.
func (p *Post) wakes(r *recipient) bool {
	switch {
	case r.named:
		return true
	case r.wait && (p.Status == StatusDone || p.Status == StatusDropped):
		return true
	case r.level() < 0:
		return false
	case r.level() == levelRank(LevelAll):
		return true
	case r.level() == levelRank(LevelTasks) && p.Status != "" && !p.Status.Quiet():
		return true
	}
	return p.Wake == WakeAll
}

func (p *Post) check() error {
	bad := func(what string) error { return fmt.Errorf("%w: post %s", ErrBadCall, what) }
	if p.Sender == 0 {
		return bad("with no sender")
	}
	if err := p.checkWhere(); err != nil {
		return bad(err.Error())
	}
	switch {
	case p.Wake != WakeNone && p.Wake != WakeNames && p.Wake != WakeAll:
		return bad("wake " + string(p.Wake))
	case p.Wake != WakeNames && len(p.Names) > 0:
		return bad("names with wake " + string(p.Wake))
	case p.Status == "":
		return nil
	case !p.Status.known() || p.Kind != ThreadTask:
		return bad("status " + string(p.Status) + " in a " + string(p.Kind) + " thread")
	case p.Status.Quiet() && p.Wake != WakeNone:
		return bad("quiet status " + string(p.Status) + " with wake " + string(p.Wake))
	}
	return nil
}

func (p *Post) checkWhere() error {
	if (p.Kind == ThreadDirect) != (p.Direct != 0) {
		return fmt.Errorf("direct recipient %d in a %s thread", p.Direct, p.Kind)
	}
	switch p.Kind {
	case ThreadTask:
		if p.Task == "" {
			return errors.New("in a task thread with no task")
		}
		fallthrough
	case ThreadPath:
		if p.Path == "" {
			return fmt.Errorf("in a %s thread with no path", p.Kind)
		}
	case ThreadDirect, ThreadAnnounce, ThreadCards:
	default:
		return fmt.Errorf("in thread kind %q", p.Kind)
	}
	if p.Thread == "" {
		return fmt.Errorf("in a %s thread with no thread", p.Kind)
	}
	return nil
}

func (s *Subscription) check() error {
	switch {
	case levelRank(s.Level) < 0:
		return fmt.Errorf("%w: level %q", ErrBadCall, s.Level)
	case s.Target.Kind != TargetPath && s.Target.Kind != TargetTask && s.Target.Kind != TargetThread:
		return fmt.Errorf("%w: target kind %q", ErrBadCall, s.Target.Kind)
	case s.Target.Key == "":
		return fmt.Errorf("%w: %s target with no key", ErrBadCall, s.Target.Kind)
	}
	switch s.Reason {
	case ReasonWork, ReasonFollow, ReasonOwner, ReasonWait, ReasonHold:
		return nil
	}
	return fmt.Errorf("%w: reason %q", ErrBadCall, s.Reason)
}

func levelRank(l Level) int {
	switch l {
	case LevelMentions:
		return 0
	case LevelTasks:
		return 1
	case LevelAll:
		return 2
	}
	return -1
}

// under reports whether p is root or below it.
func under(p, root string) bool {
	return p == root || root == "/" || strings.HasPrefix(p, root+"/")
}
