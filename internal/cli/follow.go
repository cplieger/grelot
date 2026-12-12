package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/server"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

func (r *run) follow(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	level := fs.String("wake", "", "")
	thread := fs.String("thread", "", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	t, err := r.subscriptionTarget(ctx, rest, *thread)
	if err != nil {
		return err
	}
	body := server.SubscriptionBody{Target: t}
	done := followTarget(&t)
	switch l := rule.Level(*level); {
	case t.Kind == rule.TargetPost && l != "":
		return usagef(r.verb, "a post follow wakes on every comment and takes no --wake: grelot follow %s", done)
	case t.Kind == rule.TargetPost:
	case l == "":
		l = rule.LevelMentions
		fallthrough
	case l == rule.LevelMentions, l == rule.LevelTasks, l == rule.LevelAll:
		body.Level = &l
		done += " at --wake=" + string(l)
	default:
		return usagef(r.verb, "--wake=%s is not a level: --wake=mentions, --wake=tasks or --wake=all", safe(*level))
	}
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: "/api/v1/subscriptions/follow", Body: &body}, nil); err != nil {
		return rootHint(err)
	}
	r.followed()
	fmt.Fprintf(r.Stdout, "grelot: following %s\n", done)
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
	return r.unsubscribe(ctx, &t)
}

// unsubscribe ends the caller's follow of t.
func (r *run) unsubscribe(ctx context.Context, t *server.SubscriptionTarget) error {
	q := url.Values{"kind": {string(t.Kind)}}
	switch {
	case t.Path != nil:
		q.Set(pathParam, string(*t.Path))
	case t.ID != nil:
		q.Set("id", strconv.FormatInt(int64(*t.ID), 10))
	}
	if err := r.call(ctx, &client.Request{Method: http.MethodDelete, Path: "/api/v1/subscriptions", Query: q}, nil); err != nil {
		return rootHint(err)
	}
	fmt.Fprintf(r.Stdout, "grelot: no longer following %s\n", followTarget(t))
	return nil
}

// subscriptionTarget is a follow's one target: a path, a root post or
// poll as post:<id>, or the thread --thread names. A task is followed
// with grelot work follow.
func (r *run) subscriptionTarget(ctx context.Context, rest []string, thread string) (server.SubscriptionTarget, error) {
	var t server.SubscriptionTarget
	switch {
	case thread != "" && len(rest) == 0:
		id, ok := rootID(thread)
		if !ok {
			return t, usagef(r.verb, "--thread %s is not a thread id: grelot history prints them", safe(thread))
		}
		t.Kind, t.ID = rule.TargetThread, new(id)
	case thread == "" && len(rest) == 1:
		arg := rest[0]
		if _, ok := taskID(arg); ok {
			return t, usagef(r.verb, "follow a task with grelot work follow %s", arg)
		}
		if strings.HasPrefix(arg, "poll:") || strings.HasPrefix(arg, "post:") {
			return r.postFollow(arg)
		}
		p, err := r.pathTarget(ctx, arg, threadHint)
		if err != nil {
			return t, err
		}
		t.Kind, t.Path = rule.TargetPath, new(wire.WorkPath(p))
	default:
		return t, usagef(r.verb, "name one path, post or thread: grelot %s <path>, grelot %s post:<id>, or grelot %s --thread <n>", r.verb, r.verb, r.verb)
	}
	return t, nil
}

// postFollow is the root post or poll post:<id> names; a poll is
// followed as a post, since its id is a post's.
func (r *run) postFollow(arg string) (server.SubscriptionTarget, error) {
	if n, ok := strings.CutPrefix(arg, "poll:"); ok {
		return server.SubscriptionTarget{}, usagef(r.verb, "follow a poll as a post: grelot %s post:%s", r.verb, safe(n))
	}
	id, ok := rootID(strings.TrimPrefix(arg, "post:"))
	if !ok {
		return server.SubscriptionTarget{}, usagef(r.verb, "%s names no post: write post:<id>, as grelot history prints it", safe(arg))
	}
	return server.SubscriptionTarget{Kind: rule.TargetPost, ID: new(id)}, nil
}

// rootID reads a decimal id, 1 to wire.MaxID.
func rootID(s string) (wire.RootID, bool) {
	id, err := strconv.ParseUint(s, 10, 64)
	if !isID(s) || err != nil || id == 0 || id > wire.MaxID {
		return 0, false
	}
	return wire.RootID(id), true
}

// rootHint adds to a follow's root refusal the command that fits: a task
// follow for a post id whose root is a task, and the thread follow for a
// post in a thread that takes no comments.
func rootHint(err error) error {
	ae, ok := errors.AsType[*client.APIError](err)
	switch {
	case !ok:
	case ae.Code == string(store.CodeRootKindMismatch):
		var d store.RootDetail
		if json.Unmarshal(ae.DetailJSON, &d) == nil && d.Root.Kind == rule.AboutTask && d.Root.ID > 0 {
			return &addendum{err: err, lines: []string{fmt.Sprintf("grelot: Follow the task with grelot work follow T%d", d.Root.ID)}}
		}
	case ae.Code == string(store.CodeRootElsewhere):
		return &addendum{err: err, lines: []string{"grelot: grelot follow --thread <id> follows its thread"}}
	}
	return err
}
