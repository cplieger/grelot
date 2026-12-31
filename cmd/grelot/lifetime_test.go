//go:build linux

package main_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/people/peopletest"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

const days = 24 * time.Hour

// user has the user do something, who has no program of their own and speaks through the store.
func (s *server) user(do func(ctx context.Context, st *store.Store, by rule.Who) error) {
	s.t.Helper()
	s.stop(syscall.SIGTERM)
	ctx := s.t.Context()
	st, err := store.Open(ctx, peopletest.Config(s.dir, "v9.8.7"))
	if err != nil {
		s.t.Fatal(err)
	}
	if err = errors.Join(do(ctx, st, rule.Who{Agent: rule.User}), st.Close(ctx)); err != nil {
		s.t.Fatal(err)
	}
	*s = *start(s.t, s.dir, s.addr)
}

// tree posts a plan with all that lies in it, as a script that brings one over does.
func (a agent) tree(n *wire.NewItem) (id string) {
	a.t.Helper()
	b, err := json.Marshal(n)
	if err != nil {
		a.t.Fatal(err)
	}
	call := func(method, path string, more map[string]string) *http.Response {
		r, err := http.NewRequestWithContext(a.t.Context(), method, a.server+path, strings.NewReader(string(b)))
		if err != nil {
			a.t.Fatal(err)
		}
		for k, v := range more {
			r.Header.Set(k, v)
		}
		resp, err := a.web.Do(r)
		if err != nil {
			a.t.Fatal(err)
		}
		return resp
	}
	asked := call(http.MethodGet, "/api/version", nil)
	asked.Body.Close()
	resp := call(http.MethodPost, "/api/items", map[string]string{
		"Authorization": "Bearer " + a.key, "Content-Type": "application/json", "Idempotency-Key": `"one-plan-and-no-other-one"`, "Wire-Version": asked.Header.Get("Wire-Version"),
		wire.HeaderSession: "claude-code:" + a.env["CLAUDE_CODE_SESSION_ID"],
	})
	defer resp.Body.Close()
	said, err := io.ReadAll(resp.Body)
	var p wire.Posted
	if err = errors.Join(err, json.Unmarshal(said, &p)); err != nil || resp.StatusCode != http.StatusCreated {
		a.t.Fatalf("the plan is answered %d, %v: %s", resp.StatusCode, err, said)
	}
	return strconv.FormatInt(int64(p.Item.ID), 10)
}

// ended waits until the server has ended something since its start.
func (s *server) ended(what string) {
	s.t.Helper()
	until(s.t, what, s.log, func() bool { return strings.Contains(s.log.String(), "items.sweep.done") })
}

// "Two weeks later it goes with all that lies in it, and opening it with `show`, or a word said in it, starts the two weeks
// anew." To bring a plan over is a word, however long ago its work was done.
func TestLasts_broughtOver(t *testing.T) {
	t.Parallel()
	s, ann, _, _, _ := cast(t)
	october := time.Now().Add(-80 * days)
	plan := ann.tree(&wire.NewItem{Path: "/workspace/x", Title: "Move to SQLite", Task: true, Inside: wire.Parts{
		{Word: "one", Title: "Write the tables", State: "done", At: october, Result: "nine tables"},
		{Word: "two", Title: "Carry over the queries", State: "done", At: october, Result: "all of them"},
	}})
	s.later(7 * days)
	time.Sleep(time.Second) // the first round of the clock comes with the start
	ann.ok("", "show", "/workspace/x").says("1 at /workspace/x", plan+" @ann", "Move to SQLite").silent("Not in this list")
	s.later(8 * days)
	s.ended("the end of the plan")
	ann.ok("", "show", "/workspace/x").says("Nothing is at /workspace/x.", "3 lines")
	s.later(300 * days)
	ann.ok("", "show", "/workspace/x", "--find=tables").says("done", "| Write the tables | nine tables")
	s.later(66 * days)
	s.ended("the end of the year")
	ann.run("", "show", plan).ends(1).says("there is no item " + plan)
}

// "A document stays until it is dropped, then three days more, and so does the message it lies in", also with a finished task
// beside it.
func TestLasts_design(t *testing.T) {
	t.Parallel()
	s, ann, eve, _, _ := cast(t)
	m := ann.post("/workspace/x", "how we go on", "a first thought")
	design := ann.ok("the work of weeks", "post", m, "the design", "--doc", "--desc=no change").id(`Posted (\d+) `)
	task := ann.task(m, "read it once")
	eve.ok("", "done", task, "read")
	s.later(30 * days)
	time.Sleep(time.Second)
	eve.ok("", "show", design).says("# the design", "the work of weeks")
	ann.ok("", "drop", design, "it is built")
	s.later(15 * days)
	s.ended("the end of the message")
	ann.run("", "show", design).ends(1).says("there is no item " + design)
	ann.ok("", "show", task).says("done by @eve", "| read")
}

// "Every question to `@user` with what they wrote" stays, and what they chose counts, whatever somebody says after it.
func TestLasts_answerOfTheUser(t *testing.T) {
	t.Parallel()
	s, ann, _, _, _ := cast(t)
	w := ann.task("/workspace/x", "clean up")
	q := ann.ok("may the old folders go?", "post", w, "the old folders", "--ask=@user", "--choices=yes,no", "--desc=no change").id(`Posted (\d+) `)
	s.user(func(ctx context.Context, st *store.Store, by rule.Who) error {
		_, err := st.Reply(ctx, store.Reply{By: by, To: int64(number(t, q)), Choice: "yes", Text: "but not the newest"})
		return err
	})
	ann.ok("", "inbox").says("answers you, woke you", "| but not the newest")
	yes := ann.ok("", "show", q).id(`(\d+) @user`)
	ann.ok("thanks", "reply", q)
	ann.ok("", "show", q).says("Chosen | yes: 1 (@user) | no: 0", "Answered by @user (20", "Something was said since: it waits for @user again.", "| yes", "| thanks").silent("Not yet answered")
	s.user(func(ctx context.Context, st *store.Store, by rule.Who) error {
		_, err := st.Done(ctx, store.Hand{By: by, Item: int64(number(t, q)), Result: "nothing more"})
		return err
	})
	ann.ok("", "done", q, "they go tonight")
	ann.ok("", "done", w, "clean")
	counts := func(when string) {
		t.Helper()
		t.Log(when)
		ann.ok("", "show", q).says("closed by @ann", "| they go tonight", "Chosen | yes: 1 (@user) | no: 0", "Answered by @user (20", "| yes", "| nothing more")
		ann.ok("", "show", yes).says("| but not the newest")
	}
	counts("closed")
	s.later(15 * days)
	s.ended("the end of the work")
	counts("ended")
	s.later(360 * days)
	time.Sleep(time.Second)
	counts("for a year")
}
