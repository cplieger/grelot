package product

import (
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// A thread delete removes every post in the path's thread, the opening
// post and the task's comments included, and changes no task record; the
// task's follows outlive it and route its next comment.
func TestAThreadDeleteKeepsItsTasks(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	bob := agent(t, tf, "bob")
	task := openTask(t, tf, ada.ID, "/workspace/a", "t", false)
	about := store.About{Kind: rule.AboutTask, ID: int64(task.ID)}
	c := post(t, tf, on(bob.ID, about, rule.WakeNone))
	before := getTask(t, tf, task.ID)
	if err := tf.Messages().DeleteThread(t.Context(), store.ThreadDelete{ID: c.Message.Thread, By: userID}); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []ids.MessageRef{*task.Opened, c.Message.Ref()} {
		if _, err := tf.Messages().Receipts(t.Context(), ref, userID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s outlived its thread: %v", ref, err)
		}
	}
	if _, ok := lastOpening(t, tf, task.ID); ok {
		t.Error("the task still finds an opening post")
	}
	got := getTask(t, tf, task.ID)
	if got.Title != before.Title || got.Body != before.Body || got.Tag != before.Tag || got.State != rule.Open {
		t.Errorf("after the delete the task reads %+v, want %+v", got, before)
	}
	next := post(t, tf, on(bob.ID, about, rule.WakeNone))
	if next.Message.Thread == c.Message.Thread || !woken(t, tf, next.Message.Ref())[ada.ID] {
		t.Errorf("the next comment went to thread %d and reached %v, want a new thread and the creator's follow", next.Message.Thread, woken(t, tf, next.Message.Ref()))
	}
}

// A task's opening post and its status posts are server posts: no agent
// retracts either kind, and the owner deletes the opening post like any
// post, which changes nothing on the record.
func TestRemovingATasksServerPosts(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	task := openTask(t, tf, ada.ID, "/workspace/a", "title", false)
	mustAct(t, tf, task.ID, call(rule.ActionTake, ada.ID), false)
	taken := lastStatus(t, tf, task.ID, rule.StatusTaken)
	for name, ref := range map[string]ids.MessageRef{"the opening post": *task.Opened, "a status post": messageRef(&taken)} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := retract(t, tf, ada.ID, ref); !errors.Is(err, store.ErrNotSender) {
				t.Errorf("its actor's retract answered %v, want ErrNotSender", err)
			}
		})
	}
	before := getTask(t, tf, task.ID)
	if _, first, err := ownerDelete(t, tf, *task.Opened); err != nil || !first {
		t.Fatalf("the owner's delete answered %v, first %v", err, first)
	}
	if got := getTask(t, tf, task.ID); got.Title != "title" || got.Body != before.Body || got.Tag != before.Tag {
		t.Errorf("after the opening post's delete the task reads %+v", got)
	}
	if got := listTasks(t, tf, store.TaskQuery{}); len(got) != 1 || got[0].Title != "title" {
		t.Errorf("the task list reads %+v", got)
	}
}

// A task's owner and the actors of its status posts are ids, read under
// their current names; an old name finds none of them.
func TestTaskHistoryShowsTheCurrentName(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	task := openTask(t, tf, ada.ID, "/workspace/a", "t", true)
	if err := renameTo(t, tf, ada.ID, "ann"); err != nil {
		t.Fatal(err)
	}
	got := getTask(t, tf, task.ID)
	actors := map[ids.Identity]bool{}
	for _, m := range statusPosts(t, tf, task.ID) {
		actors[m.Actor] = true
	}
	opening, ok := lastOpening(t, tf, task.ID)
	if !ok {
		t.Fatal("no opening post")
	}
	actors[opening.Actor] = true
	who := append([]ids.Identity{got.Owner}, slices.Collect(maps.Keys(actors))...)
	names, err := tf.Identities().Names(t.Context(), who)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range who {
		if id != ada.ID || names[id].Name != "ann" {
			t.Errorf("identity %d renders %+v, want ada's id under ann", id, names[id])
		}
	}
	if got := listTasks(t, tf, store.TaskQuery{Owner: ada.ID}); len(got) != 1 {
		t.Errorf("the owner's list after the rename is %v", taskIDs(got))
	}
}

// The fan-out of a task's opening post: it reaches the followers of every
// path above its home and no sibling's.
func TestFanOutOfAnOpenedTask(t *testing.T) {
	tf := newFile(t, nil)
	opener := agent(t, tf, "opener", "/workspace/elsewhere")
	parent := agent(t, tf, "parent", "/workspace/z")
	grand := agent(t, tf, "grand", "/workspace/z")
	sibling := agent(t, tf, "sibling", "/workspace/z")
	follow(t, tf, pathFollow(parent.ID, "/workspace/app", rule.LevelTasks))
	follow(t, tf, pathFollow(grand.ID, "/", rule.LevelAll))
	follow(t, tf, pathFollow(sibling.ID, "/workspace/app/other", rule.LevelAll))
	task := openTask(t, tf, opener.ID, "/workspace/app/internal/x", "t", false)
	got := woken(t, tf, *task.Opened)
	if !got[parent.ID] || !got[grand.ID] || len(got) != 2 {
		t.Errorf("the opening post reached %v, want parent and grand woken, not the sibling", got)
	}
}
