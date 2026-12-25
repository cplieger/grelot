//go:build linux

package talk

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
)

// RefusalError is a refusal with its reason: Code is one of the constants below,
// Text one sentence that names the way out.
type RefusalError struct{ Code, Text string }

func (r *RefusalError) Error() string { return r.Text }

// The reasons for a refusal.
const (
	NotRegistered = "not_registered"
	Asleep        = "asleep"
	NameTaken     = "agent_name_taken"
	Invalid       = "not_as_needed"
	NotFound      = "not_there"
	FileHeld      = "file_held"
	StillHolds    = "still_holds"
	NotYours      = "not_yours"
	TooLate       = "too_late"
	Replaced      = "replaced"
	Full          = "full"
	TooFast       = "too_fast"
	Over          = "session_over"
	TaskTaken     = "task_taken"
)

func refuse(code, format string, a ...any) error {
	return &RefusalError{Code: code, Text: fmt.Sprintf(format, a...)}
}

const (
	maxAbout   = 280
	maxPaths   = 16
	maxFollows = 64
	// maxAgents bounds the names of one key, the sleeping and gone ones too.
	maxAgents = 200
	minLease  = time.Minute
	maxLease  = 7 * 24 * time.Hour
)

var (
	namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,46}[a-z0-9]$`)
	// reserved are names a text means something else by.
	reserved = []string{"all", "user", "grelot", "announce"}
)

// Speaker is who asks: the key it came with and the session it says.
type Speaker struct{ Key, Session string }

// tool is the program the session runs in.
func (s Speaker) tool() string { return toolOf(s.Session) }

func toolOf(session string) string { tool, _, _ := strings.Cut(session, ":"); return tool }

// Registration is what an agent says of itself. TakeOver takes a name whose
// old session still counts as awake.
type Registration struct {
	Name, About string
	Paths       []string
	Host, OS    string
	Lease       time.Duration
	TakeOver    bool
}

// Registered says what a registration came to: a new name, or the agent's
// own old one with its box.
type Registered struct {
	Agent
	Back bool // the name was asleep or in another session, and is this session's now
}

// Agent is an agent as others see it.
type Agent struct {
	ID      uint64
	Name    string
	About   string
	Paths   []string
	Follows []string
	Posts   []uint64
	Tasks   []uint64 // followed ones
	Host    string
	OS      string
	Tool    string
	Key     string // whose key it came with: one for each machine
	Since   time.Time
	Until   time.Time
	Lease   time.Duration
	Awake   bool
	Read    uint64 // the newest message it has read
}

func (a *agent) view(id uint64, now time.Time) Agent {
	return Agent{
		ID: id, Name: a.Name, About: a.About, Paths: a.Paths, Follows: a.Follows, Posts: a.Posts, Tasks: a.Tasks, Host: a.Host, OS: a.OS,
		Tool: toolOf(a.Session), Key: a.Key, Since: a.Since, Until: a.Until, Lease: a.Lease, Awake: a.awake(now), Read: a.Read,
	}
}

func line(what, s string, most int) error {
	if n := utf8.RuneCountInString(s); n == 0 || n > most || !utf8.ValidString(s) || strings.ContainsFunc(s, unicode.IsControl) {
		return refuse(Invalid, "%s must be 1 to %d characters on one line", what, most)
	}
	return nil
}

func checkPath(p string) error {
	if !path.IsAbs(p) || path.Clean(p) != p || len(p) > 1024 || !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl) {
		return refuse(Invalid, "%q is no path here: write it from the root, such as /workspace/<repo>, without a slash at the end", p)
	}
	return nil
}

func (r *Registration) check() error {
	if !namePattern.MatchString(r.Name) || slices.Contains(reserved, r.Name) {
		return refuse(Invalid, "a name has 2 to 48 lowercase letters, digits and hyphens, begins and ends with a letter or digit, and is none of %s", strings.Join(reserved, ", "))
	}
	if err := checkLease(r.Lease); err != nil {
		return err
	}
	return checkSelf(&r.About, r.Paths)
}

func checkLease(d time.Duration) error {
	if d < minLease || d > maxLease {
		return refuse(Invalid, "the lease must lie between %s and %s", minLease, maxLease)
	}
	return nil
}

func checkSelf(about *string, paths []string) error {
	if about != nil {
		if err := line("the description", *about, maxAbout); err != nil {
			return err
		}
	}
	if len(paths) > maxPaths {
		return refuse(Invalid, "at most %d paths", maxPaths)
	}
	for _, p := range paths {
		if err := checkPath(p); err != nil {
			return err
		}
	}
	return nil
}

// Register gives s a name. An own name that sleeps, or whose session is gone
// or taken over, comes back with its box: own means the same key and tool.
func (t *Talk) Register(ctx context.Context, s Speaker, r *Registration) (Registered, error) {
	var out Registered
	if s.Session == "" || s.tool() == "" {
		return out, refuse(Invalid, "grelot cannot tell your session")
	}
	if err := r.check(); err != nil {
		return out, err
	}
	// A name that slept comes back without its tasks: others may have counted
	// on them being free.
	if err := t.freeAsleep(ctx); err != nil {
		return out, err
	}
	err := t.DB.Update(ctx, func(tx *bolttable.Tx) error {
		return register(tx, s, r, &out)
	})
	if err == nil {
		t.fresh(out.ID)
	}
	return out, err
}

// register writes the row of the name r asks for, and says in out what became
// of it.
func register(tx *bolttable.Tx, s Speaker, r *Registration, out *Registered) error {
	now := time.Now()
	id, old, found, err := named(tx.Read(), r.Name)
	if err != nil {
		return err
	}
	current, err := giveWay(tx, s, id, now)
	if err != nil {
		return err
	}
	a := agent{Since: now}
	if !found {
		id, err = newName(tx, s.Key)
	} else {
		if !current {
			err = mayTake(s, r, &old, now)
		}
		if err == nil {
			a, out.Back, err = goOn(tx, id, &old, current, now)
		}
	}
	if err != nil {
		return err
	}
	a.Name, a.About, a.Paths, a.Key, a.Session = r.Name, r.About, r.Paths, s.Key, s.Session
	a.Host, a.OS, a.Lease, a.Until, a.Left = r.Host, r.OS, r.Lease, now.Add(r.Lease), false
	out.Agent = a.view(id, now)
	return agents.Put(tx, id, &a)
}

// giveWay reports whether s is the agent id already. A session that is awake
// under another name is refused; its own sleeping name gives way.
func giveWay(tx *bolttable.Tx, s Speaker, id uint64, now time.Time) (bool, error) {
	mine, me, have, err := speaking(tx.Read(), s)
	switch {
	case err != nil || !have:
		return false, err
	case mine == id:
		return true, nil
	case me.awake(now):
		return false, refuse(NameTaken, "this session is @%s already: change it with grelot set --name, or leave with grelot bye", me.Name)
	}
	me.Session = ""
	return false, agents.Put(tx, mine, &me)
}

// mayTake decides whether s may have the name of old, which is not its own
// now.
func mayTake(s Speaker, r *Registration, old *agent, now time.Time) error {
	switch {
	case old.Key != s.Key || toolOf(old.Session) != s.tool() && old.Session != "":
		return refuse(NameTaken, "@%s is taken until %s: choose another name", r.Name, stamp(old.ends()))
	case old.awake(now) && !r.TakeOver:
		return refuse(NameTaken, "@%s is awake in another session of yours: if that session is gone, repeat with --take-over", r.Name)
	}
	return nil
}

// goOn is the row the name of old goes on with: old itself, with its box,
// while it has one, and else a new one. back says that the name was asleep or
// in another session.
func goOn(tx *bolttable.Tx, id uint64, old *agent, current bool, now time.Time) (a agent, back bool, err error) {
	if old.here(now) {
		return *old, !current || !old.awake(now), nil
	}
	return agent{Since: now, Wrote: old.Wrote}, false, emptyBox(tx, id)
}

// newName takes the number for a new name of key, when the key has room.
func newName(tx *bolttable.Tx, key string) (uint64, error) {
	if err := roomFor(tx.Read(), key); err != nil {
		return 0, err
	}
	return agents.NextID(tx)
}

// roomFor refuses a new name for a key that has too many.
func roomFor(r *bolttable.ReadTx, key string) error {
	n := 0
	err := agents.Scan(r, bolttable.Range{}, func(_ uint64, a *agent) (bool, error) {
		if a.Key == key {
			n++
		}
		return true, nil
	})
	if err == nil && n >= maxAgents {
		return refuse(Full, "this machine has %d names already: leave with grelot bye where one is no longer needed", n)
	}
	return err
}

// emptyBox removes what an agent that is gone left unread.
func emptyBox(tx *bolttable.Tx, id uint64) error {
	return boxes.Scan(tx.Read(), bolttable.Range{Prefix: ordkey.AppendUint64(nil, id)}, func(k slotKey, _ *slot) (bool, error) {
		_, err := boxes.Delete(tx, k)
		return err == nil, err
	})
}

func named(r *bolttable.ReadTx, name string) (id uint64, a agent, found bool, err error) {
	hit, found, err := byName.Lookup(r, []byte(name))
	if err != nil || !found {
		return 0, a, false, err
	}
	a, found, err = agents.Get(r, hit.RowKey)
	return hit.RowKey, a, found, err
}

// speaking finds the agent of s, awake or asleep.
func speaking(r *bolttable.ReadTx, s Speaker) (id uint64, a agent, found bool, err error) {
	hit, found, err := bySession.Lookup(r, sessionKey(s.Key, s.Session))
	if err != nil || !found {
		return 0, a, false, err
	}
	a, found, err = agents.Get(r, hit.RowKey)
	return hit.RowKey, a, found && a.here(time.Now()), err
}

// self is speaking for whoever must be awake.
func self(r *bolttable.ReadTx, s Speaker) (uint64, agent, error) {
	id, a, found, err := speaking(r, s)
	switch {
	case err != nil:
		return 0, a, err
	case !found:
		return 0, a, refuse(NotRegistered, "this session has no name: run grelot help, then grelot register")
	case !a.awake(time.Now()):
		return 0, a, refuse(Asleep, "@%s fell asleep at %s: run grelot register %s again, and its messages are there", a.Name, stamp(a.Until), a.Name)
	}
	return id, a, nil
}

// Me answers the speaker's own agent.
func (t *Talk) Me(ctx context.Context, s Speaker) (Agent, error) {
	var me Agent
	err := t.DB.View(ctx, func(r *bolttable.ReadTx) error {
		id, a, err := self(r, s)
		me = a.view(id, time.Now())
		return err
	})
	if err == nil {
		t.sign(me.ID)
	}
	return me, err
}

// Change is what an agent changes of itself; nil keeps a part.
type Change struct {
	Name, About *string
	Paths       []string
	Lease       *time.Duration // also renews
}

// Set changes the speaker's agent.
func (t *Talk) Set(ctx context.Context, s Speaker, c *Change) error {
	_, err := t.edit(ctx, s, func(tx *bolttable.Tx, id uint64, a *agent) error {
		return a.apply(tx.Read(), id, c)
	})
	return err
}

func (a *agent) apply(r *bolttable.ReadTx, id uint64, c *Change) error {
	if err := checkSelf(c.About, c.Paths); err != nil {
		return err
	}
	if c.Lease != nil {
		if err := checkLease(*c.Lease); err != nil {
			return err
		}
	}
	if c.Name != nil {
		if err := a.rename(r, id, *c.Name); err != nil {
			return err
		}
	}
	if c.About != nil {
		a.About = *c.About
	}
	if c.Paths != nil {
		a.Paths = c.Paths
	}
	if c.Lease != nil {
		a.Lease, a.Until = *c.Lease, time.Now().Add(*c.Lease)
	}
	return nil
}

// rename gives a the name, when it is one and no other agent has it.
func (a *agent) rename(r *bolttable.ReadTx, id uint64, name string) error {
	if name == a.Name {
		return nil
	}
	if err := (&Registration{Name: name, About: "x", Lease: minLease}).check(); err != nil {
		return err
	}
	other, _, found, err := named(r, name)
	if err != nil {
		return err
	}
	if found && other != id {
		return refuse(NameTaken, "@%s is taken: choose another name", name)
	}
	a.Name = name
	return nil
}

// edit changes the speaker's row in one save.
func (t *Talk) edit(ctx context.Context, s Speaker, fn func(*bolttable.Tx, uint64, *agent) error) (Agent, error) {
	var me Agent
	err := t.DB.Update(ctx, func(tx *bolttable.Tx) error {
		id, a, err := self(tx.Read(), s)
		if err != nil {
			return err
		}
		if err := fn(tx, id, &a); err != nil {
			return err
		}
		me = a.view(id, time.Now())
		return agents.Put(tx, id, &a)
	})
	if err == nil {
		t.sign(me.ID)
	}
	return me, err
}

// Follow follows a path, or the post with that number; on=false ends it.
func (t *Talk) Follow(ctx context.Context, s Speaker, p string, post uint64, on bool) error {
	if err := checkFollowed(p, post); err != nil {
		return err
	}
	_, err := t.edit(ctx, s, func(tx *bolttable.Tx, me uint64, a *agent) error {
		if post != 0 {
			first, err := followedPost(tx.Read(), me, post, on)
			if err != nil {
				return err
			}
			post = first
		}
		if p != "" {
			a.Follows = toggle(a.Follows, p, on)
		} else {
			a.Posts = toggle(a.Posts, post, on)
		}
		if len(a.Follows) > maxFollows || len(a.Posts) > maxFollows {
			return refuse(Invalid, "at most %d followed paths and as many posts: end one first with grelot unfollow", maxFollows)
		}
		return nil
	})
	return err
}

// FollowTask follows the task with that number; on=false ends it. Closed ones
// are forgotten.
func (t *Talk) FollowTask(ctx context.Context, s Speaker, id uint64, on bool) error {
	_, err := t.edit(ctx, s, func(tx *bolttable.Tx, _ uint64, a *agent) error {
		if _, found, err := tasks.Get(tx.Read(), id); err != nil || !found && on {
			return cmpErr(err, refuse(NotFound, "there is no task T%d", id))
		}
		a.Tasks = slices.DeleteFunc(slices.Clone(a.Tasks), func(old uint64) bool {
			t, found, err := tasks.Get(tx.Read(), old)
			return err == nil && (!found || t.closed())
		})
		if a.Tasks = toggle(a.Tasks, id, on); len(a.Tasks) > maxFollows {
			return refuse(Invalid, "at most %d followed tasks: end one first with grelot unfollow", maxFollows)
		}
		return nil
	})
	return err
}

// checkFollowed refuses what names not exactly one of a path and a post.
func checkFollowed(p string, post uint64) error {
	if (p == "") == (post == 0) {
		return refuse(Invalid, "name a path or the number of a post")
	}
	if p == "" {
		return nil
	}
	return checkPath(p)
}

// followedPost is the number that following post means: of a reply, its first
// message. Only a new follow asks that me may read them.
func followedPost(r *bolttable.ReadTx, me, post uint64, on bool) (uint64, error) {
	m, err := readable(r, me, post)
	if err != nil && on {
		return 0, err
	}
	if m.First == 0 {
		return post, nil
	}
	if _, err := readable(r, me, m.First); err != nil && on {
		return 0, err
	}
	return m.First, nil
}

func toggle[T comparable](list []T, v T, on bool) []T {
	list = slices.DeleteFunc(slices.Clone(list), func(x T) bool { return x == v })
	if on {
		list = append(list, v)
	}
	return list
}

// Leave ends the speaker's agent. It is refused while it holds files or owns
// tasks.
func (t *Talk) Leave(ctx context.Context, s Speaker) error {
	var gone uint64
	err := t.DB.Update(ctx, func(tx *bolttable.Tx) error {
		id, a, err := self(tx.Read(), s)
		if err != nil {
			return err
		}
		if err := keepsBack(tx.Read(), id); err != nil {
			return err
		}
		gone = id
		a.Left, a.Until = true, time.Now()
		return agents.Put(tx, id, &a)
	})
	if err == nil {
		t.fresh(gone)
	}
	return err
}

// keepsBack refuses while agent id holds a file or owns a task.
func keepsBack(r *bolttable.ReadTx, id uint64) error {
	var holds []string
	if err := byBy.Scan(r, bolttable.Range{Prefix: ordkey.AppendUint64(nil, id)}, func(h bolttable.IndexHit[string]) (bool, error) {
		holds = append(holds, h.RowKey)
		return true, nil
	}); err != nil {
		return err
	}
	if len(holds) > 0 {
		return refuse(StillHolds, "you still hold %s: free them first with grelot release", strings.Join(holds, ", "))
	}
	own, err := owned(r, id)
	if err == nil && len(own) > 0 {
		err = refuse(StillHolds, "you still own %s: end each with grelot task done, or hand it on with grelot task free or give", strings.Join(own, ", "))
	}
	return err
}

// Who lists every agent that has a box, by name; the sleeping ones too when
// asleep is set.
func (t *Talk) Who(ctx context.Context, asleep bool) (list []Agent, err error) {
	list = []Agent{}
	err = t.DB.View(ctx, func(r *bolttable.ReadTx) error {
		now := time.Now()
		return agents.Scan(r, bolttable.Range{}, func(id uint64, a *agent) (bool, error) {
			if a.awake(now) || asleep && a.here(now) {
				list = append(list, a.view(id, now))
			}
			return true, nil
		})
	})
	slices.SortFunc(list, func(a, b Agent) int { return strings.Compare(a.Name, b.Name) })
	return list, err
}
