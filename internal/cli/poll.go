package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/server"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// maxBallots bounds --ballots as the server bounds ballot_count.
const maxBallots = 1000

func (r *run) poll(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	var paths, options list
	fs.Var(&paths, "paths", "")
	fs.Var(&options, "options", "")
	name := fs.String("name", "", "")
	desc := fs.String("desc", "", "")
	closes := fs.String("closes", "", "")
	ballots := fs.String("ballots", "", "")
	task := fs.String("task", "", "")
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return usagef(r.verb, "name the target and the question: grelot poll <target> <question> --options '<key>,<key>' --closes=<d> --name <name> --paths '<path>[,<path>...]' --desc <text>, the context on stdin")
	}
	p, err := r.pollBody(options, *closes, *ballots, *task)
	if err != nil {
		return err
	}
	if ferr := r.requireFields(*name, *desc, paths); ferr != nil {
		return ferr
	}
	body, err := readBody(r.Stdin)
	if err != nil {
		return err
	}
	target, err := r.pollTarget(ctx, rest[0])
	if err != nil {
		return err
	}
	b := server.PostBody{Subject: wire.Subject(rest[1]), Body: wire.PostText(body), About: &server.PostAbout{Kind: rule.AboutNone}, Target: &target, Poll: &p}
	b.Wake, b.Names = wakeOf(body)
	got, finding, local, err := r.send(ctx, &b, body, *name, *desc, paths)
	if err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(&got)
	}
	r.posted(&got, rest[0], finding, local)
	if got.ClosesAt != nil {
		fmt.Fprintf(r.Stdout, "grelot: %s is open until %s\n", got.Ref, stamp(*got.ClosesAt))
	}
	fmt.Fprintf(r.Stdout, "grelot: vote with grelot post --about=poll:%d --choice=<key> <subject>; read the ballots with grelot history --about=poll:%d\n", got.Ref.ID, got.Ref.ID)
	return nil
}

// pollTarget is a poll's target: a path's thread or announce. A direct
// thread takes no ballots, and a task is linked with --task.
func (r *run) pollTarget(ctx context.Context, to string) (server.PostTarget, error) {
	if strings.HasPrefix(to, "@") {
		return server.PostTarget{}, usagef(r.verb, "Polls go to a path or to announce; name the voters with @names in the poll")
	}
	if _, ok := taskID(to); ok {
		return server.PostTarget{}, usagef(r.verb, "a poll goes to a path or to announce: link the task with --task=%s", to)
	}
	return r.postTarget(ctx, to)
}

// pollBody reads the poll's flags; the server checks the option keys.
func (r *run) pollBody(options list, closes, ballots, task string) (server.PollBody, error) {
	var p server.PollBody
	if len(options) == 0 {
		return p, usagef(r.verb, "a poll names its options: --options 'A,B'")
	}
	for _, o := range options {
		p.Options = append(p.Options, wire.OptionKey(o))
	}
	if closes == "" {
		return p, usagef(r.verb, "a poll closes: give --closes=<d>, from 1m to 168h")
	}
	d, ok := closeAfter(closes)
	if !ok {
		return p, usagef(r.verb, "--closes=%s is not a time from 1m to 168h in whole minutes: write it as --closes=90m or --closes=2h", safe(closes))
	}
	p.ClosesInMS = new(wire.ClosesInMS(d.Milliseconds()))
	if ballots != "" {
		n, err := strconv.Atoi(ballots)
		if err != nil || n < 1 || n > maxBallots {
			return p, usagef(r.verb, "--ballots=%s is not a count from 1 to %d", safe(ballots), maxBallots)
		}
		p.BallotCount = new(wire.BallotCount(n))
	}
	if task != "" {
		id, ok := taskID(task)
		if !ok {
			return p, usagef(r.verb, "--task=%s is not a task: name it T<n>, as grelot work prints it", safe(task))
		}
		p.Task = new(wire.RootID(id))
	}
	return p, nil
}

// closeAfter reads --closes: hours and minutes only, so the time is whole
// minutes, from 1m to the server's 7 days.
func closeAfter(s string) (time.Duration, bool) {
	if strings.Trim(s, "0123456789hm") != "" {
		return 0, false
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < wire.MinClosesInMS*time.Millisecond || d > wire.MaxClosesInMS*time.Millisecond {
		return 0, false
	}
	return d, true
}
