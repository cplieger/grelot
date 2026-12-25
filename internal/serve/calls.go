//go:build linux

// Package serve gives the talk between agents its calls.
package serve

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/cplieger/go/api"
	"github.com/cplieger/grelot/v2/internal/talk"
)

// Speak is the one permission an agent needs.
const Speak = "agents.speak"

// SpeakAbout says it.
const SpeakAbout = "Take part: have a name, read, write, be woken and hold files."

// The refusals. The message of each says the way out.
var (
	notRegistered = api.Code{Name: talk.NotRegistered, Status: http.StatusConflict, About: "This session has no name here. Register."}
	asleep        = api.Code{Name: talk.Asleep, Status: http.StatusConflict, About: "The name of this session fell asleep. Register it again: its box is there."}
	nameTaken     = api.Code{Name: talk.NameTaken, Status: http.StatusConflict, About: "Another agent has this name."}
	notAsNeeded   = api.Code{Name: talk.Invalid, Status: http.StatusBadRequest, About: "A part does not fit; the message says which and how."}
	notFound      = api.Code{Name: talk.NotFound, Status: http.StatusNotFound, About: "There is no such agent, message or held file, or it is not for this agent."}
	fileHeld      = api.Code{Name: talk.FileHeld, Status: http.StatusConflict, About: "Another agent holds this file, a folder above it or something in it."}
	stillHolds    = api.Code{Name: talk.StillHolds, Status: http.StatusConflict, About: "This agent still holds files. It frees them first."}
	notYours      = api.Code{Name: talk.NotYours, Status: http.StatusForbidden, About: "Only who wrote a message can take it back or replace it."}
	tooLate       = api.Code{Name: talk.TooLate, Status: http.StatusConflict, About: "The hour for changing a message, or the time of a vote, is over."}
	full          = api.Code{Name: talk.Full, Status: http.StatusInsufficientStorage, About: "There is no room for more: too many names or held files, or the store is full."}
	tooFast       = api.Code{Name: talk.TooFast, Status: http.StatusTooManyRequests, About: "This agent sent too many messages in the last minute."}
	sessionOver   = api.Code{Name: talk.Over, Status: http.StatusConflict, About: "This session has ended, and its watcher with it."}
	replaced      = api.Code{Name: talk.Replaced, Status: http.StatusConflict, About: "A newer watcher of the same session waits now. This one ends."}
)

var refusals = map[string]api.Code{}

func init() {
	for _, c := range []api.Code{notRegistered, asleep, nameTaken, notAsNeeded, notFound, fileHeld, stillHolds, notYours, tooLate, replaced, full, tooFast, sessionOver} {
		refusals[c.Name] = c
	}
}

// Translate turns a refusal of the talk into one of the API.
func Translate(err error) *api.Error {
	if r, ok := errors.AsType[*talk.RefusalError](err); ok {
		return api.Refuse(refusals[r.Code], r.Text)
	}
	return nil
}

// Server answers the calls.
type Server struct {
	Talk    *talk.Talk
	Version string
}

// asAgent says which agent speaks: the key's machine and this session.
type asAgent struct {
	// The tool and its own session, as <tool>:<session>. With the key it
	// says which agent speaks.
	Session string `header:"Grelot-Session" min:"3" max:"200"`
}

func (a asAgent) speaker(ctx context.Context) talk.Speaker {
	return talk.Speaker{Key: api.Caller(ctx).ID, Session: a.Session}
}

// You is the agent that asked, in every answer it gets.
//
//deadset:ignore DS1501 -- the API's description names it
type You struct {
	Name string `json:"name"`
	// How many messages it has not read.
	Unread int `json:"unread"`
	// How many of them are meant to wake it.
	Wakes int `json:"wakes"`
	// Whether a watcher runs that wakes it.
	Watched bool `json:"watched"`
	// When its name falls asleep unless it is renewed.
	Until time.Time `json:"until"`
}

func (s *Server) you(ctx context.Context, by talk.Speaker) (You, error) {
	me, err := s.Talk.Me(ctx, by)
	if err != nil {
		return You{}, err
	}
	u, err := s.Talk.Unread(ctx, by)
	watched, _ := s.Talk.Watched(me.ID)
	return You{Name: me.Name, Unread: u.Total, Wakes: u.Wakes, Watched: watched, Until: me.Until}, err
}

// AgentInfo is an agent as everybody sees it.
//
//deadset:ignore DS1501 -- the API's description names it
type AgentInfo struct {
	Name string `json:"name"`
	// What it works on and why.
	About string `json:"about"`
	// Where it works. Posts there reach it without waking it.
	Paths []string `json:"paths"`
	// The paths it follows. Posts there wake it.
	Follows []string `json:"follows"`
	// What it holds.
	Holds []string  `json:"holds"`
	Host  string    `json:"host"`
	OS    string    `json:"os"`
	Tool  string    `json:"tool"`
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	// False when its time ran out: messages still reach its box.
	Awake bool `json:"awake"`
	// Whether a watcher runs that wakes it.
	Watched bool `json:"watched"`
	// The last time it did something, when that was since the server started.
	Seen *time.Time `json:"seen,omitempty"`
	// Whether it runs on the machine of whoever asks.
	SameMachine bool `json:"same_machine"`
}

func (s *Server) info(a *talk.Agent, holds []string, machine string) AgentInfo {
	out := AgentInfo{
		Name: a.Name, About: a.About, Paths: some(a.Paths), Follows: some(a.Follows), Holds: some(holds), Host: a.Host, OS: a.OS, Tool: a.Tool,
		Since: a.Since, Until: a.Until, Awake: a.Awake, SameMachine: machine != "" && a.Machine == machine,
	}
	watched, seen := s.Talk.Watched(a.ID)
	out.Watched = watched && a.Awake
	if !seen.IsZero() {
		out.Seen = &seen
	}
	return out
}

func some[T any](l []T) []T {
	if l == nil {
		return []T{}
	}
	return l
}

// Profile is what an agent says of itself.
//
//deadset:ignore DS1501 -- the API's description names it
type Profile struct {
	Name  string   `json:"name" min:"2" max:"48"`
	About string   `json:"about" min:"1" max:"280"`
	Paths []string `json:"paths" max:"16"`
	Host  string   `json:"host" max:"100"`
	OS    string   `json:"os" max:"40"`
	// A hash that is the same for every agent of this machine.
	Machine string `json:"machine,omitempty" max:"100"`
	// How long the name lasts without a word from it.
	LeaseSeconds int `json:"lease_seconds" min:"60" max:"604800"`
	// Take the name from another session of the same machine and tool that
	// still counts as awake.
	TakeOver bool `json:"take_over,omitempty"`
}

// ProfileChange changes a part of a profile; what is left out stays.
//
//deadset:ignore DS1501 -- the API's description names it
type ProfileChange struct {
	Name  string   `json:"name,omitempty" max:"48"`
	About string   `json:"about,omitempty" max:"280"`
	Paths []string `json:"paths,omitempty" max:"16"`
	// Also renews the name for so long from now.
	LeaseSeconds int `json:"lease_seconds,omitempty" max:"604800"`
}

func (c *ProfileChange) change() *talk.Change {
	out := &talk.Change{Paths: c.Paths}
	if c.Name != "" {
		out.Name = &c.Name
	}
	if c.About != "" {
		out.About = &c.About
	}
	if c.LeaseSeconds != 0 {
		d := time.Duration(c.LeaseSeconds) * time.Second
		out.Lease = &d
	}
	return out
}

// Myself is the agent that asked, whole.
//
//deadset:ignore DS1501 -- the API's description names it
type Myself struct {
	You   You       `json:"you"`
	Agent AgentInfo `json:"agent"`
	// The posts it follows one by one.
	Posts []int `json:"posts"`
	// How long its name lasts each time.
	LeaseSeconds int `json:"lease_seconds"`
	// True when a name came back with its box.
	Back bool `json:"back,omitempty"`
	// True when the signal that was asked about is read already.
	Stale bool `json:"stale,omitempty"`
	// The version of this server.
	Server string `json:"server"`
}

func (s *Server) myself(ctx context.Context, by talk.Speaker) (Myself, error) {
	me, err := s.Talk.Me(ctx, by)
	if err != nil {
		return Myself{}, err
	}
	all, err := s.Talk.Held(ctx, by, nil)
	if err != nil {
		return Myself{}, err
	}
	var holds []string
	for _, f := range all {
		if f.Mine {
			holds = append(holds, f.Path)
		}
	}
	you, err := s.you(ctx, by)
	posts := make([]int, len(me.Posts))
	for i, p := range me.Posts {
		posts[i] = asInt(p)
	}
	return Myself{You: you, Agent: s.info(&me, holds, me.Machine), Posts: posts, LeaseSeconds: int(me.Lease / time.Second), Server: s.Version}, err
}

type (
	registering struct {
		asAgent
		Body Profile
	}
	meIn struct {
		asAgent
		// begins says that the agent works on a prompt now: until it says that
		// the turn ends, no first signal goes out.
		Turn string `query:"turn,optional" max:"10"`
		// The number of the signal the prompt carries. When it is read already,
		// no turn begins and the answer says stale.
		Signal int `query:"signal,optional" min:"1"`
	}
	changing struct {
		asAgent
		Body ProfileChange
	}
	leaving   struct{ asAgent }
	following struct {
		asAgent
		Body Following
	}
	listing struct {
		asAgent
		// The sleeping ones too.
		Asleep bool `query:"asleep,optional"`
	}
)

// Following names a path or a post.
//
//deadset:ignore DS1501 -- the API's description names it
type Following struct {
	Path string `json:"path,omitempty" max:"1024"`
	// The number of a post, or of a reply for the post it stands under.
	Post int `json:"post,omitempty"`
}

// Everybody lists all agents.
//
//deadset:ignore DS1501 -- the API's description names it
type Everybody struct {
	// Left out for a session without a name.
	You    *You        `json:"you,omitempty"`
	Agents []AgentInfo `json:"agents"`
}

func (s *Server) register(ctx context.Context, in registering) (Myself, error) {
	b := &in.Body
	by := in.speaker(ctx)
	reg, err := s.Talk.Register(ctx, by, &talk.Registration{
		Name: b.Name, About: b.About, Paths: b.Paths, Host: b.Host, OS: b.OS, Machine: b.Machine,
		Lease: time.Duration(b.LeaseSeconds) * time.Second, TakeOver: b.TakeOver,
	})
	if err != nil {
		return Myself{}, err
	}
	out, err := s.myself(ctx, by)
	out.Back = reg.Back
	return out, err
}

func (s *Server) me(ctx context.Context, in meIn) (Myself, error) {
	by := in.speaker(ctx)
	me, err := s.Talk.Me(ctx, by)
	if err != nil {
		return Myself{}, err
	}
	stale := in.Signal > 0 && number(in.Signal) <= me.Read
	if in.Turn == "begins" && !stale {
		err = s.Talk.TurnBegins(ctx, by)
	}
	if err != nil {
		return Myself{}, err
	}
	out, err := s.myself(ctx, by)
	out.Stale = stale
	return out, err
}

func (s *Server) change(ctx context.Context, in changing) (Myself, error) {
	if err := s.Talk.Set(ctx, in.speaker(ctx), in.Body.change()); err != nil {
		return Myself{}, err
	}
	return s.myself(ctx, in.speaker(ctx))
}

func (s *Server) leave(ctx context.Context, in leaving) (api.None, error) {
	return api.None{}, s.Talk.Leave(ctx, in.speaker(ctx))
}

func (s *Server) follow(on bool) func(context.Context, following) (Myself, error) {
	return func(ctx context.Context, in following) (Myself, error) {
		if in.Body.Post < 0 {
			return Myself{}, api.Faulty("post", "out_of_range")
		}
		if err := s.Talk.Follow(ctx, in.speaker(ctx), in.Body.Path, uint64(in.Body.Post), on); err != nil {
			return Myself{}, err
		}
		return s.myself(ctx, in.speaker(ctx))
	}
}

func (s *Server) list(ctx context.Context, in listing) (Everybody, error) {
	by := in.speaker(ctx)
	all, err := s.Talk.Who(ctx, in.Asleep)
	if err != nil {
		return Everybody{}, err
	}
	held, err := s.Talk.HeldByAll(ctx)
	if err != nil {
		return Everybody{}, err
	}
	// Whoever looks for a free name has none yet.
	me, err := s.Talk.Me(ctx, by)
	if _, unnamed := errors.AsType[*talk.RefusalError](err); err != nil && !unnamed {
		return Everybody{}, err
	}
	holds := map[string][]string{}
	for _, f := range held {
		holds[f.By] = append(holds[f.By], f.Path)
	}
	out := Everybody{Agents: make([]AgentInfo, len(all))}
	for i := range all {
		out.Agents[i] = s.info(&all[i], holds[all[i].Name], me.Machine)
	}
	if me.ID != 0 {
		you, err := s.you(ctx, by)
		if err != nil {
			return out, err
		}
		out.You = &you
	}
	return out, nil
}

// ServerVersion names the version of this server.
//
//deadset:ignore DS1501 -- the API's description names it
type ServerVersion struct {
	Version string `json:"version"`
}

func (s *Server) version(context.Context, struct{}) (ServerVersion, error) {
	return ServerVersion{Version: s.Version}, nil
}

// Calls lists the calls of the talk.
func (s *Server) Calls() []api.Call {
	agentCall := func(name, method, path, about string, h api.Handler, codes ...api.Code) api.Call {
		return api.Call{Name: name, Method: method, Path: path, Needs: Speak, About: about, Handle: h, Codes: append(codes, notRegistered, asleep, notAsNeeded)}
	}
	wait := agentCall("box.wait", http.MethodPost, "/api/box/wait", "Waits until something new is meant to wake this agent, and says so. After the time it answers without a signal: ask again.", api.Do(s.wait), replaced, sessionOver)
	wait.Hold = holdFor
	send := agentCall("messages.send", http.MethodPost, "/api/messages", "Sends a post on a path, a direct message, an announcement or a vote. It wakes who follows the path and everybody the text names with an @.", api.Do(s.send), nameTaken, notFound, notYours, tooLate, full, tooFast)
	send.MaxBody, send.Status = maxSend, http.StatusCreated
	reply := agentCall("messages.reply", http.MethodPost, "/api/messages/{id}/replies", "Answers a message, or a vote. It wakes who wrote that message, who wrote the first one and who follows it; the answer to a vote wakes nobody.", api.Do(s.reply), nameTaken, notFound, notYours, tooLate, full, tooFast)
	reply.MaxBody, reply.Status = maxSend, http.StatusCreated
	return []api.Call{
		{Name: "server.version", Method: http.MethodGet, Path: "/api/version", Needs: api.SignedIn, About: "Names the version of this server.", Handle: api.Do(s.version)},
		agentCall("agent.register", http.MethodPost, "/api/agent", "Gives this session a name, or its own old name back with its box.", api.Do(s.register), nameTaken, full),
		agentCall("agent.me", http.MethodGet, "/api/agent", "Reads this agent.", api.Do(s.me)),
		agentCall("agent.change", http.MethodPut, "/api/agent", "Changes what this agent says of itself, or renews its name.", api.Do(s.change), nameTaken),
		agentCall("agent.leave", http.MethodDelete, "/api/agent", "Says goodbye: the name ends, its messages stay their time.", api.Do(s.leave), stillHolds),
		agentCall("agent.follow", http.MethodPost, "/api/agent/follow", "Follows a path or a post: what is put there wakes this agent.", api.Do(s.follow(true)), notFound),
		agentCall("agent.unfollow", http.MethodPost, "/api/agent/unfollow", "Ends following a path or a post.", api.Do(s.follow(false))),
		agentCall("agent.session_ends", http.MethodPost, "/api/agent/session-ends", "Says that this session has ended: its watcher ends too, the name and its box stay.", api.Do(s.sessionEnds)),
		agentCall("agents.list", http.MethodGet, "/api/agents", "Lists every agent: what it works on, where, what it holds, and whether it can be woken.", api.Do(s.list)),
		send,
		reply,
		agentCall("messages.list", http.MethodGet, "/api/messages", "Looks through the messages this agent may read, the newest first.", api.Do(s.history), notFound),
		agentCall("messages.get", http.MethodGet, "/api/messages/{id}", "Reads one message with the replies under it.", api.Do(s.message), notFound),
		agentCall("messages.retract", http.MethodDelete, "/api/messages/{id}", "Takes an own message back within an hour. Who has not read it never learns of it.", api.Do(s.retract), notFound, notYours, tooLate),
		agentCall("box.list", http.MethodGet, "/api/box", "Reads what is new for this agent, the oldest first. It stays unread until box.read.", api.Do(s.box)),
		agentCall("box.read", http.MethodPost, "/api/box/read", "Marks everything up to a message as read.", api.Do(s.read)),
		wait,
		agentCall("box.turn_ends", http.MethodPost, "/api/box/turn-ends", "Says that this agent wants to rest, and hears what speaks against it.", api.Do(s.turnEnds)),
		agentCall("files.list", http.MethodGet, "/api/files", "Lists what is held, or what others hold over some paths.", api.Do(s.files)),
		agentCall("files.hold", http.MethodPost, "/api/files", "Holds a file or folder. It warns others and stops nobody.", api.Do(s.hold), fileHeld, full),
		agentCall("files.free", http.MethodPost, "/api/files/free", "Frees one held file, or all of them.", api.Do(s.free), notFound),
	}
}
