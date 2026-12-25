//go:build linux

package serve

import (
	"context"
	"math"
	"time"

	"github.com/cplieger/go/api"
	"github.com/cplieger/grelot/internal/talk"
)

const (
	// holdFor is how long a wait is held: under the minute after which a
	// proxy may cut a silent line.
	holdFor = 55 * time.Second
	// mostSeconds is the longest wait a caller gets, answered in time.
	mostSeconds = int(holdFor/time.Second) - 1
	// maxSend is the largest message with its frame, all of it escaped.
	maxSend = 512 << 10
)

// Message is a message as this agent reads it.
//
//deadset:ignore DS1501 -- the API's description names it
type Message struct {
	ID   int       `json:"id"`
	Kind talk.Kind `json:"kind"`
	// Who wrote it; empty when it is this server's own word, or the agent is
	// long gone.
	From string `json:"from"`
	Host string `json:"host"`
	// The path it stands on.
	Path string `json:"path,omitempty"`
	// The task it opens or is about.
	Task int `json:"task,omitempty"`
	// Of a reply: the message all of them stand under.
	First int `json:"first,omitempty"`
	// Of a reply: the message it answers.
	Answers int `json:"answers,omitempty"`
	// Of a direct message: who got it.
	To      []string  `json:"to,omitempty"`
	Subject string    `json:"subject"`
	Text    string    `json:"text"`
	At      time.Time `json:"at"`
	// The message that took its place.
	Newer int `json:"newer,omitempty"`
	// Its sender took it back.
	Taken bool `json:"taken,omitempty"`
	// Of an answer to a vote.
	Choice string    `json:"choice,omitempty"`
	Vote   *VoteInfo `json:"vote,omitempty"`
	// How many replies stand under it.
	Replies int `json:"replies"`
	// In a box: why it is there.
	Why talk.Why `json:"why,omitempty"`
	// In a box: whether it is meant to wake.
	Wakes bool `json:"wakes,omitempty"`
}

// VoteInfo is how a vote stands.
//
//deadset:ignore DS1501 -- the API's description names it
type VoteInfo struct {
	Options []VoteOption `json:"options"`
	// The asker is told at so many answers.
	Wanted int       `json:"wanted,omitempty"`
	Until  time.Time `json:"until"`
	Closed bool      `json:"closed"`
}

// VoteOption is one answer to choose and who chose it.
//
//deadset:ignore DS1501 -- the API's description names it
type VoteOption struct {
	Text string   `json:"text"`
	By   []string `json:"by"`
}

// asInt is a message's number as the calls carry it. Numbers come from a
// counter and never reach 2^63, so the cap changes none.
func asInt(n uint64) int { return int(min(n, math.MaxInt)) }

func message(m *talk.Message) Message {
	out := Message{
		ID: asInt(m.ID), Kind: m.Kind, From: m.From, Host: m.Host, Path: m.Path, Task: asInt(m.Task), First: asInt(m.First), Answers: asInt(m.Answers), To: m.To,
		Subject: m.Subject, Text: m.Body, At: m.At, Newer: asInt(m.Newer), Taken: m.Taken, Choice: m.Choice, Replies: m.Replies, Why: m.Why, Wakes: m.Wakes,
	}
	if m.Vote != nil {
		out.Vote = &VoteInfo{Wanted: m.Vote.Wanted, Until: m.Vote.Until, Closed: m.Vote.Closed, Options: []VoteOption{}}
		for _, o := range m.Vote.Options {
			out.Vote.Options = append(out.Vote.Options, VoteOption{Text: o.Text, By: o.By})
		}
	}
	return out
}

func messages(l []talk.Message) []Message {
	out := make([]Message, len(l))
	for i := range l {
		out[i] = message(&l[i])
	}
	return out
}

// Letter is a message to send. It goes to one place: a path, some agents or
// everybody.
//
//deadset:ignore DS1501 -- the API's description names it
type Letter struct {
	Path      string   `json:"path,omitempty" max:"1024"`
	To        []string `json:"to,omitempty" max:"50"`
	Everybody bool     `json:"everybody,omitempty"`
	Subject   string   `json:"subject" min:"1" max:"120"`
	Text      string   `json:"text" min:"1" max:"65536"`
	// An own message under an hour old whose place this one takes.
	Replaces int `json:"replaces,omitempty"`
	// Makes it a vote.
	Vote *VoteNew `json:"vote,omitempty"`
	// Changes the sender's profile in the same save.
	Self *ProfileChange `json:"self,omitempty"`
}

// VoteNew is a question with answers to choose from.
//
//deadset:ignore DS1501 -- the API's description names it
type VoteNew struct {
	Options []string `json:"options" min:"2" max:"20"`
	// Tell the asker at so many answers.
	Wanted  int `json:"wanted,omitempty" max:"1000"`
	Minutes int `json:"minutes" min:"1" max:"10080"`
}

// Answer is a reply to send.
//
//deadset:ignore DS1501 -- the API's description names it
type Answer struct {
	Text string `json:"text,omitempty" max:"65536"`
	// The chosen answer of a vote.
	Choice   string         `json:"choice,omitempty" max:"120"`
	Replaces int            `json:"replaces,omitempty"`
	Self     *ProfileChange `json:"self,omitempty"`
}

// Delivery says what became of a message.
//
//deadset:ignore DS1501 -- the API's description names it
type Delivery struct {
	You You `json:"you"`
	ID  int `json:"id"`
	// Whom it wakes.
	Woken []Reached `json:"woken"`
	// How many others find it in their box without being woken.
	Quiet int `json:"quiet"`
	// What the sender should know, such as a name nobody has.
	Notes []string `json:"notes"`
}

// Reached is an agent a message was to wake.
//
//deadset:ignore DS1501 -- the API's description names it
type Reached struct {
	Name string `json:"name"`
	// False when nothing wakes it now: it reads the message when its session
	// next runs.
	Listens bool `json:"listens"`
	// The last time it did something, when that was since the server started.
	Seen        *time.Time `json:"seen,omitempty"`
	SameMachine bool       `json:"same_machine"`
}

type (
	sending struct {
		asAgent
		Repeat api.Once
		Body   Letter
	}
	replying struct {
		asAgent
		Repeat api.Once
		ID     int `path:"id" min:"1"`
		Body   Answer
	}
	oneMessage struct {
		asAgent
		ID int `path:"id" min:"1"`
	}
	showing struct {
		asAgent
		ID int `path:"id" min:"1"`
		// Only the replies after this one.
		After int `query:"after,optional" min:"1"`
		pageOf
	}
	// pageOf bounds an answer.
	pageOf struct {
		// At most so many messages.
		Limit int `query:"limit,optional" min:"1" max:"200"`
		// About so many bytes of text, 524288 at most; the last message may pass it.
		Bytes int `query:"bytes,optional" min:"1" max:"524288"`
	}
	searching struct {
		asAgent
		// There or below.
		Path string `query:"path,optional" max:"1024"`
		// The name of who wrote it.
		From string `query:"from,optional" max:"48"`
		// In the subject or the text. With it, or with from, replies are listed too.
		Text string `query:"text,optional" max:"200"`
		// Older than this message.
		Before int `query:"before,optional" min:"1"`
		pageOf
	}
	boxIn struct {
		asAgent
		pageOf
	}
	readUpTo struct {
		asAgent
		Body ReadUpTo
	}
	waiting struct {
		asAgent
		// How long to wait; 54 when left out.
		Seconds int `query:"seconds,optional" min:"1" max:"54"`
		// The watcher ends with a signal, so that none runs until it is started
		// again.
		Leaves bool `query:"leaves,optional"`
	}
	ending struct {
		asAgent
		// This turn was held already and only ends now.
		Again bool `query:"again,optional"`
	}
	pathsOf struct {
		asAgent
		// Only what others hold at, above or in one of these.
		Path []string `query:"path,optional" max:"256"`
	}
	holding struct {
		asAgent
		Body Hold
	}
	freeing struct {
		asAgent
		Body FreePath
	}
)

func (s *Server) send(ctx context.Context, in sending) (Delivery, error) {
	b := &in.Body
	d := talk.Draft{Path: b.Path, To: b.To, Everybody: b.Everybody, Subject: b.Subject, Body: b.Text, Replaces: number(b.Replaces)}
	if b.Vote != nil {
		d.Options, d.Wanted, d.Open = b.Vote.Options, b.Vote.Wanted, time.Duration(b.Vote.Minutes)*time.Minute
	}
	return s.deliver(ctx, in.asAgent, b.Self, &d)
}

func (s *Server) reply(ctx context.Context, in replying) (Delivery, error) {
	b := &in.Body
	return s.deliver(ctx, in.asAgent, b.Self, &talk.Draft{Answers: number(in.ID), Body: b.Text, Choice: b.Choice, Replaces: number(b.Replaces)})
}

// number is a message's number; none is under 1.
func number(n int) uint64 { return uint64(max(n, 0)) }

func (s *Server) deliver(ctx context.Context, a asAgent, self *ProfileChange, d *talk.Draft) (Delivery, error) {
	by := a.speaker(ctx)
	var c *talk.Change
	if self != nil {
		c = self.change()
	}
	sent, err := s.Talk.Send(ctx, by, c, d)
	if err != nil {
		return Delivery{}, err
	}
	out := Delivery{ID: asInt(sent.ID), Woken: s.reached(&sent), Quiet: sent.Quiet, Notes: some(sent.Notes)}
	if w := secretWarning(sent.ID, d.Subject, d.Body); w != "" {
		out.Notes = append(out.Notes, w)
	}
	if out.You, err = s.you(ctx, by); err != nil {
		// It is sent, whatever happened to the session since.
		out.You = You{Name: sent.Me.Name, Until: sent.Me.Until}
	}
	return out, nil
}

// reached says of everybody a message was to wake whether something wakes it.
func (s *Server) reached(sent *talk.Sent) []Reached {
	out := make([]Reached, 0, len(sent.Woken))
	for i := range sent.Woken {
		w := &sent.Woken[i]
		r := Reached{Name: w.Name, SameMachine: w.Key == sent.Me.Key}
		listens, seen := s.Talk.Watched(w.ID)
		// Whoever did something in the last five minutes is at work, and sees
		// it when the turn ends.
		r.Listens = w.Awake && (listens || time.Since(seen) < 5*time.Minute)
		if !seen.IsZero() {
			r.Seen = &seen
		}
		out = append(out, r)
	}
	return out
}

func (s *Server) retract(ctx context.Context, in oneMessage) (api.None, error) {
	return api.None{}, s.Talk.Retract(ctx, in.speaker(ctx), number(in.ID))
}

// MessageList is a list of messages.
//
//deadset:ignore DS1501 -- the API's description names it
type MessageList struct {
	You      You       `json:"you"`
	Messages []Message `json:"messages"`
	// Whether there are more that did not fit.
	More bool `json:"more"`
}

func (p pageOf) page() talk.Page { return talk.Page{Messages: orElse(p.Limit, 50), Bytes: p.Bytes} }

// Conversation is a message with the replies under it.
//
//deadset:ignore DS1501 -- the API's description names it
type Conversation struct {
	You     You       `json:"you"`
	Message Message   `json:"message"`
	Replies []Message `json:"replies"`
	// Whether there are later replies that did not fit: ask with after.
	More bool `json:"more"`
}

func (s *Server) history(ctx context.Context, in searching) (MessageList, error) {
	by := in.speaker(ctx)
	l, more, err := s.Talk.History(ctx, by, &talk.Question{Path: in.Path, From: in.From, Text: in.Text, Before: number(in.Before), Page: in.page()})
	if err != nil {
		return MessageList{}, err
	}
	out := MessageList{Messages: messages(l), More: more}
	out.You, err = s.you(ctx, by)
	return out, err
}

func orElse(n, or int) int {
	if n == 0 {
		return or
	}
	return n
}

func (s *Server) message(ctx context.Context, in showing) (Conversation, error) {
	by := in.speaker(ctx)
	c, err := s.Talk.Message(ctx, by, number(in.ID), number(in.After), in.page())
	if err != nil {
		return Conversation{}, err
	}
	out := Conversation{Message: message(&c.Message), Replies: messages(c.Replies), More: c.More}
	out.You, err = s.you(ctx, by)
	return out, err
}

func (s *Server) box(ctx context.Context, in boxIn) (MessageList, error) {
	by := in.speaker(ctx)
	b, err := s.Talk.Box(ctx, by, in.page())
	if err != nil {
		return MessageList{}, err
	}
	out := MessageList{Messages: messages(b.Messages), More: b.Unread.Total > len(b.Messages)}
	out.You, err = s.you(ctx, by)
	return out, err
}

// ReadUpTo names the newest message that was read.
//
//deadset:ignore DS1501 -- the API's description names it
type ReadUpTo struct {
	UpTo int `json:"up_to" min:"1"`
}

// Standing is only how the agent stands.
//
//deadset:ignore DS1501 -- the API's description names it
type Standing struct {
	You You `json:"you"`
}

func (s *Server) read(ctx context.Context, in readUpTo) (Standing, error) {
	by := in.speaker(ctx)
	if err := s.Talk.Read(ctx, by, number(in.Body.UpTo)); err != nil {
		return Standing{}, err
	}
	you, err := s.you(ctx, by)
	return Standing{You: you}, err
}

// Signal says that something waits to be read.
//
//deadset:ignore DS1501 -- the API's description names it
type Signal struct {
	// The newest message that is meant to wake; 0 when nothing came in time.
	Newest int `json:"newest"`
	// How many of them there are.
	Count int `json:"count"`
}

func (s *Server) wait(ctx context.Context, in waiting) (Signal, error) {
	by := in.speaker(ctx)
	ctx, cancel := context.WithTimeout(ctx, time.Duration(orElse(in.Seconds, mostSeconds))*time.Second)
	defer cancel()
	sig, err := s.Talk.Wait(ctx, by, in.Leaves)
	if err != nil || sig == nil {
		return Signal{}, err
	}
	return Signal{Newest: asInt(sig.Newest), Count: sig.Count}, nil
}

// Rest is what speaks against resting now.
//
//deadset:ignore DS1501 -- the API's description names it
type Rest struct {
	You You `json:"you"`
	// True when something meant to wake it came since a turn was last held.
	Fresh bool `json:"fresh"`
	// True once each time the watcher has stopped: nothing would wake it.
	WatcherStopped bool `json:"watcher_stopped"`
}

func (s *Server) turnEnds(ctx context.Context, in ending) (Rest, error) {
	by := in.speaker(ctx)
	r, err := s.Talk.TurnEnds(ctx, by, in.Again)
	if err != nil {
		return Rest{}, err
	}
	you, err := s.you(ctx, by)
	return Rest{You: you, Fresh: r.Fresh, WatcherStopped: r.Stopped}, err
}

func (s *Server) sessionEnds(ctx context.Context, in ending) (api.None, error) {
	return api.None{}, s.Talk.SessionEnds(ctx, in.speaker(ctx))
}

// HeldFile is a held file or folder.
//
//deadset:ignore DS1501 -- the API's description names it
type HeldFile struct {
	Path string `json:"path"`
	By   string `json:"by"`
	// Whether whoever asks holds it.
	Mine  bool      `json:"mine"`
	Why   string    `json:"why"`
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
}

// HeldFiles is a list of them.
//
//deadset:ignore DS1501 -- the API's description names it
type HeldFiles struct {
	You   You        `json:"you"`
	Files []HeldFile `json:"files"`
}

// Hold says what to hold, why and for how long.
//
//deadset:ignore DS1501 -- the API's description names it
type Hold struct {
	Path    string `json:"path" min:"1" max:"1024"`
	Why     string `json:"why" min:"1" max:"280"`
	Seconds int    `json:"seconds" min:"60" max:"604800"`
}

// FreePath names what to free; everything when it is left out.
//
//deadset:ignore DS1501 -- the API's description names it
type FreePath struct {
	Path string `json:"path,omitempty" max:"1024"`
}

// Freed lists what was freed.
//
//deadset:ignore DS1501 -- the API's description names it
type Freed struct {
	You   You      `json:"you"`
	Paths []string `json:"paths"`
}

func heldFile(f *talk.File) HeldFile {
	return HeldFile{Path: f.Path, By: f.By, Mine: f.Mine, Why: f.Why, Since: f.Since, Until: f.Until}
}

func (s *Server) files(ctx context.Context, in pathsOf) (HeldFiles, error) {
	by := in.speaker(ctx)
	l, err := s.Talk.Held(ctx, by, in.Path)
	if err != nil {
		return HeldFiles{}, err
	}
	out := HeldFiles{Files: make([]HeldFile, len(l))}
	for i := range l {
		out.Files[i] = heldFile(&l[i])
	}
	out.You, err = s.you(ctx, by)
	return out, err
}

func (s *Server) hold(ctx context.Context, in holding) (HeldFiles, error) {
	by := in.speaker(ctx)
	f, err := s.Talk.Hold(ctx, by, in.Body.Path, in.Body.Why, time.Duration(in.Body.Seconds)*time.Second)
	if err != nil {
		return HeldFiles{}, err
	}
	you, err := s.you(ctx, by)
	return HeldFiles{You: you, Files: []HeldFile{heldFile(&f)}}, err
}

func (s *Server) free(ctx context.Context, in freeing) (Freed, error) {
	by := in.speaker(ctx)
	l, err := s.Talk.Free(ctx, by, in.Body.Path)
	if err != nil {
		return Freed{}, err
	}
	you, err := s.you(ctx, by)
	return Freed{You: you, Paths: l}, err
}
