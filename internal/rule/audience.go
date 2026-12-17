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
	ThreadDirect   ThreadKind = "direct"
	ThreadAnnounce ThreadKind = "announce"
	ThreadCards    ThreadKind = "cards"
)

// Values lists every ThreadKind, in the order the document does.
func (ThreadKind) Values() []string {
	return []string{string(ThreadPath), string(ThreadDirect), string(ThreadAnnounce), string(ThreadCards)}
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

// The target kinds. A task or post target is a root's follow, matched only
// by the comments on that root.
const (
	TargetPath   TargetKind = "path"
	TargetThread TargetKind = "thread"
	TargetTask   TargetKind = "task"
	TargetPost   TargetKind = "post"
)

// Values lists every TargetKind, in the order the document does.
func (TargetKind) Values() []string {
	return []string{string(TargetPath), string(TargetThread), string(TargetTask), string(TargetPost)}
}

// Bytes bounds a kind read from a query.
func (TargetKind) Bytes() (lo, hi int) { return 0, len(TargetThread) }

// root reports whether k is a root's follow, which carries no level.
func (k TargetKind) root() bool { return k == TargetTask || k == TargetPost }

// Target is a subscription's target: a path, a thread id, or a root's key,
// a task id or a post id.
type Target struct {
	Kind TargetKind
	Key  string
}

// Subscription is one routing row of identity Who. Level is empty on a
// task or post target and set on every other.
type Subscription struct {
	Target Target
	Level  Level
	Reason Reason
	Who    int64
}

// AboutKind is what a post is about: none for a root, or the kind of the
// root a comment is on.
type AboutKind string

// The about kinds.
const (
	AboutNone AboutKind = "none"
	AboutTask AboutKind = "task"
	AboutPost AboutKind = "post"
	AboutPoll AboutKind = "poll"
)

// Values lists every AboutKind, in the order the document does.
func (AboutKind) Values() []string {
	return []string{string(AboutNone), string(AboutTask), string(AboutPost), string(AboutPoll)}
}

// Status is a server post's kind.
type Status string

// The status kinds: the task kinds, then the poll kinds.
const (
	StatusOpened      Status = "opened"
	StatusDrafted     Status = "drafted"
	StatusPromoted    Status = "promoted"
	StatusReady       Status = "ready"
	StatusTaken       Status = "taken"
	StatusGiven       Status = "given"
	StatusStarted     Status = "started"
	StatusUnowned     Status = "unowned"
	StatusDraftDue    Status = "draft_due"
	StatusDone        Status = "done"
	StatusDropped     Status = "dropped"
	StatusPollReached Status = "poll_reached"
	StatusPollClosed  Status = "poll_closed"
)

// Values lists every Status, in the order the document does.
func (Status) Values() []string {
	return []string{
		string(StatusOpened), string(StatusDrafted), string(StatusPromoted), string(StatusReady), string(StatusTaken), string(StatusGiven),
		string(StatusStarted), string(StatusUnowned), string(StatusDraftDue), string(StatusDone), string(StatusDropped),
		string(StatusPollReached), string(StatusPollClosed),
	}
}

// Quiet reports whether s is posted with wake none: it reaches the task's
// owner and followers without waking them.
func (s Status) Quiet() bool { return s == StatusDrafted || s == StatusStarted }

func (s Status) opens() bool { return s == StatusOpened || s == StatusPromoted }

func (s Status) poll() bool { return s == StatusPollReached || s == StatusPollClosed }

func (s Status) task() bool {
	switch s {
	case StatusDrafted, StatusReady, StatusTaken, StatusGiven, StatusStarted, StatusUnowned, StatusDraftDue, StatusDone, StatusDropped:
		return true
	default:
		return false
	}
}

// Post is the part of a post the audience reads. Path is a path post's
// path, a task comment's home path; Thread is the post's thread id. A
// comment names its root by About and Root (the task or post id); Author
// is the root post's sender, or a task's owner, else its creator, 0 for
// none. A Server post carries Status, Opens on an opening post, and its
// actor as Sender. Names are a WakeNames post's resolved names, possibly
// none. Members, on an announcement only, is every identity it reaches.
type Post struct {
	Kind    ThreadKind
	About   AboutKind
	Path    string
	Root    string
	Thread  string
	Wake    Wake
	Status  Status
	Names   []int64
	Members []int64
	Sender  int64
	Direct  int64
	Author  int64
	Opens   int
	Server  bool
}

// Delivery is one recipient's delivery, woken or quiet.
type Delivery struct {
	Who   int64
	Woken bool
}

// recipient is what the routes that reach one identity of a root add up
// to. pathRank is 0 until a path row matches.
type recipient struct {
	pathLevel   Level
	threadLevel Level
	pathRank    int
	thread      bool
	named       bool
}

// byPath takes the path row s: the most specific path sets the path
// level, the highest among rows at one path.
func (r *recipient) byPath(s *Subscription) {
	rank := len(s.Target.Key)
	if rank > r.pathRank || (rank == r.pathRank && levelRank(s.Level) > levelRank(r.pathLevel)) {
		r.pathLevel, r.pathRank = s.Level, rank
	}
}

// byThread takes a thread row at level l, keeping the highest.
func (r *recipient) byThread(l Level) {
	if !r.thread || levelRank(l) > levelRank(r.threadLevel) {
		r.threadLevel, r.thread = l, true
	}
}

// level is the recipient's effective level as levelRank, -1 for none.
func (r *recipient) level() int {
	l := -1
	if r.pathRank > 0 {
		l = levelRank(r.pathLevel)
	}
	if r.thread {
		l = max(l, levelRank(r.threadLevel))
	}
	return l
}

// Audience computes p's deliveries over the subscription rows the caller
// read for it; a row p does not match is ignored. The answer holds one
// delivery per recipient in id order, never the sender's, woken when any
// way it is reached wakes it. A malformed post or row is ErrBadCall.
func Audience(p *Post, subs []Subscription) ([]Delivery, error) {
	if err := p.check(); err != nil {
		return nil, err
	}
	for i := range subs {
		if err := subs[i].check(); err != nil {
			return nil, err
		}
	}
	var woken map[int64]bool
	if p.About == AboutNone {
		woken = p.rootAudience(subs)
	} else {
		woken = p.commentAudience(subs)
	}
	out := make([]Delivery, 0, len(woken))
	for _, who := range slices.Sorted(maps.Keys(woken)) {
		if who != p.Sender {
			out = append(out, Delivery{Who: who, Woken: woken[who]})
		}
	}
	return out, nil
}

// rootAudience is a root's: its path's rows at or above it and its thread's
// rows, by their levels, an announcement's members, and the agents it
// names or is sent to. The most
// specific path row sets the path level, the highest among rows at one
// path; thread rows keep their highest level apart.
func (p *Post) rootAudience(subs []Subscription) map[int64]bool {
	routes := map[int64]*recipient{}
	at := func(who int64) *recipient {
		r, ok := routes[who]
		if !ok {
			r = &recipient{}
			routes[who] = r
		}
		return r
	}
	for i := range subs {
		s := &subs[i]
		switch t := s.Target; {
		case t.Kind == TargetPath && p.Kind == ThreadPath && Under(p.Path, t.Key):
			at(s.Who).byPath(s)
		case t.Kind == TargetThread && t.Key == p.Thread:
			at(s.Who).byThread(s.Level)
		}
	}
	for _, id := range p.Members {
		at(id)
	}
	for _, id := range p.Names {
		at(id).named = true
	}
	if p.Direct != 0 {
		at(p.Direct).named = true
	}
	out := make(map[int64]bool, len(routes))
	for who, r := range routes {
		out[who] = r.named || p.Wake == WakeAll || r.level() == levelRank(LevelAll)
	}
	return out
}

// commentAudience is a comment's: its root's author and followers and the
// agents it names; on a server comment the wait rows on done or dropped
// and, about a task, the path rows that wake on its status. Path and
// thread rows never match an agent's comment.
func (p *Post) commentAudience(subs []Subscription) map[int64]bool {
	out := map[int64]bool{}
	reach := func(who int64, woken bool) { out[who] = out[who] || woken }
	if p.Author != 0 {
		reach(p.Author, p.wakesFollowers())
	}
	if p.Status == StatusPollReached {
		return out
	}
	rootKind := TargetPost
	if p.About == AboutTask {
		rootKind = TargetTask
	}
	outcome := p.Status == StatusDone || p.Status == StatusDropped
	for i := range subs {
		s := &subs[i]
		switch t := s.Target; {
		case t.Kind != rootKind || t.Key != p.Root:
		case s.Reason != ReasonWait:
			reach(s.Who, p.wakesFollowers())
		case outcome:
			reach(s.Who, true)
		}
	}
	if p.Server && p.About == AboutTask {
		for _, who := range p.statusPathRows(subs) {
			reach(who, true)
		}
	}
	for _, id := range p.Names {
		reach(id, true)
	}
	return out
}

// statusPathRows answers the identities whose most specific path row at
// or above a task status post's path wakes on it: level all on every
// kind, level tasks on every kind but the quiet ones.
func (p *Post) statusPathRows(subs []Subscription) []int64 {
	paths := map[int64]*recipient{}
	for i := range subs {
		s := &subs[i]
		if s.Target.Kind != TargetPath || !Under(p.Path, s.Target.Key) {
			continue
		}
		if paths[s.Who] == nil {
			paths[s.Who] = &recipient{}
		}
		paths[s.Who].byPath(s)
	}
	var out []int64
	for who, r := range paths {
		if r.pathLevel == LevelAll || (r.pathLevel == LevelTasks && !p.Status.Quiet()) {
			out = append(out, who)
		}
	}
	return out
}

// wakesFollowers reports whether a comment wakes its root's author and
// followers: every comment but a ballot and a quiet status post.
func (p *Post) wakesFollowers() bool {
	if p.Server {
		return !p.Status.Quiet()
	}
	return p.About != AboutPoll
}

func (p *Post) check() error {
	bad := func(what string) error { return fmt.Errorf("%w: post %s", ErrBadCall, what) }
	if p.Sender == 0 && !p.Server {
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
	}
	if err := p.checkAbout(); err != nil {
		return bad(err.Error())
	}
	return p.checkStatus()
}

func (p *Post) checkAbout() error {
	switch p.About {
	case AboutNone:
		if p.Root != "" || p.Author != 0 {
			return errors.New("root with a root of its own")
		}
		return nil
	case AboutTask, AboutPost, AboutPoll:
	default:
		return fmt.Errorf("about %q", p.About)
	}
	switch {
	case p.Root == "":
		return fmt.Errorf("about a %s with no root", p.About)
	case p.Kind == ThreadDirect:
		return errors.New("comment in a direct thread")
	case p.About == AboutPoll && !p.Server && p.Wake != WakeNone:
		return errors.New("ballot with wake " + string(p.Wake))
	case !p.Server && p.Wake == WakeAll:
		return errors.New("comment with wake all")
	}
	return nil
}

func (p *Post) checkStatus() error {
	bad := func(what string) error {
		return fmt.Errorf("%w: post status %q %s", ErrBadCall, p.Status, what)
	}
	switch {
	case p.Server && p.Status == "":
		return bad("on a server post")
	case !p.Server && p.Status != "":
		return bad("on an agent's post")
	case p.Status == "":
		return nil
	case p.Status.opens():
		if p.About != AboutNone || p.Kind != ThreadPath || p.Opens < 1 || p.Wake != WakeAll {
			return bad("off an opening post")
		}
		return nil
	case p.Opens != 0:
		return bad("opening tasks")
	}
	return p.checkComment(bad)
}

// checkComment checks a server comment's status against its root.
func (p *Post) checkComment(bad func(string) error) error {
	switch {
	case p.Status.task():
		if p.About != AboutTask || p.Kind != ThreadPath {
			return bad("not about a task in its path thread")
		}
	case p.Status.poll():
		if p.About != AboutPoll {
			return bad("not about a poll")
		}
	default:
		return bad("unknown")
	}
	if p.Status.Quiet() && p.Wake != WakeNone {
		return bad("with wake " + string(p.Wake))
	}
	return nil
}

func (p *Post) checkWhere() error {
	if (p.Kind == ThreadDirect) != (p.Direct != 0) {
		return fmt.Errorf("direct recipient %d in a %s thread", p.Direct, p.Kind)
	}
	if p.Kind != ThreadAnnounce && len(p.Members) > 0 {
		return fmt.Errorf("members in a %s thread", p.Kind)
	}
	switch p.Kind {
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
	switch k := s.Target.Kind; {
	case k != TargetPath && k != TargetThread && !k.root():
		return fmt.Errorf("%w: target kind %q", ErrBadCall, k)
	case k.root() && s.Level != "":
		return fmt.Errorf("%w: level %q on a %s target", ErrBadCall, s.Level, k)
	case !k.root() && levelRank(s.Level) < 0:
		return fmt.Errorf("%w: level %q", ErrBadCall, s.Level)
	case s.Target.Key == "":
		return fmt.Errorf("%w: %s target with no key", ErrBadCall, k)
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

// Under reports whether p is root or below it.
func Under(p, root string) bool {
	return p == root || root == "/" || strings.HasPrefix(p, root+"/")
}
