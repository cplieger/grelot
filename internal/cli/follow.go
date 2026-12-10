package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/server"
	"github.com/cplieger/grelot/v2/internal/wire"
)

func (r *run) follow(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	level := fs.String("wake", string(rule.LevelMentions), "")
	thread := fs.String("thread", "", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	switch rule.Level(*level) {
	case rule.LevelMentions, rule.LevelTasks, rule.LevelAll:
	default:
		return usagef(r.verb, "--wake=%s is not a level: --wake=mentions, --wake=tasks or --wake=all", safe(*level))
	}
	t, err := r.subscriptionTarget(ctx, rest, *thread)
	if err != nil {
		return err
	}
	body := server.SubscriptionBody{Target: t, Level: rule.Level(*level)}
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: "/api/v1/subscriptions/follow", Body: &body}, nil); err != nil {
		return err
	}
	r.followed()
	fmt.Fprintf(r.Stdout, "grelot: following %s at --wake=%s\n", followTarget(&t), *level)
	return nil
}

func (r *run) unfollow(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	thread := fs.String("thread", "", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	t, err := r.subscriptionTarget(ctx, rest, *thread)
	if err != nil {
		return err
	}
	q := url.Values{}
	switch {
	case t.Path != nil:
		q.Set(pathParam, string(*t.Path))
	case t.Task != nil:
		q.Set("task", strconv.FormatUint(uint64(*t.Task), 10))
	case t.Thread != nil:
		q.Set("thread", strconv.FormatUint(uint64(*t.Thread), 10))
	}
	if err := r.call(ctx, &client.Request{Method: http.MethodDelete, Path: "/api/v1/subscriptions", Query: q}, nil); err != nil {
		return err
	}
	fmt.Fprintf(r.Stdout, "grelot: no longer following %s\n", followTarget(&t))
	return nil
}

// subscriptionTarget is a follow's one target: a path, a task as T<n>, or
// the thread --thread names.
func (r *run) subscriptionTarget(ctx context.Context, rest []string, thread string) (server.SubscriptionTarget, error) {
	var t server.SubscriptionTarget
	switch {
	case thread != "" && len(rest) == 0:
		id, err := strconv.ParseUint(thread, 10, 64)
		if err != nil || id == 0 || id > wire.MaxID {
			return t, usagef(r.verb, "--thread %s is not a thread id: grelot history prints them", safe(thread))
		}
		t.Thread = new(wire.ThreadID(id))
	case thread == "" && len(rest) == 1:
		if id, ok := taskID(rest[0]); ok {
			t.Task = &id
			return t, nil
		}
		p, err := r.pathTarget(ctx, rest[0], threadHint)
		if err != nil {
			return t, err
		}
		t.Path = new(wire.WorkPath(p))
	default:
		return t, usagef(r.verb, "name one path, task or thread: grelot %s <path>|T<n>, or grelot %s --thread <n>", r.verb, r.verb)
	}
	return t, nil
}
