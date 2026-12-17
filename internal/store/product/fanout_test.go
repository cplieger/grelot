package product

import (
	"maps"
	"testing"

	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
)

// A post under a path reaches the followers of every path above it, as
// the web UI branch's parent-path notices did, and no sibling's.
func TestFanOutReachesParentPathFollowers(t *testing.T) {
	tf := newFile(t, nil)
	poster := agent(t, tf, "poster", "/workspace/elsewhere")
	parent := agent(t, tf, "parent", "/workspace/z")
	grand := agent(t, tf, "grand", "/workspace/z")
	sibling := agent(t, tf, "sibling", "/workspace/z")
	follow(t, tf, pathFollow(parent.ID, "/workspace/app", rule.LevelMentions))
	follow(t, tf, pathFollow(grand.ID, "/", rule.LevelAll))
	follow(t, tf, pathFollow(sibling.ID, "/workspace/app/other", rule.LevelAll))
	p := post(t, tf, root(poster.ID, at("/workspace/app/internal/x"), rule.WakeNone))
	want := map[ids.Identity]bool{parent.ID: false, grand.ID: true}
	if got := woken(t, tf, p.Message.Ref()); !maps.Equal(got, want) {
		t.Errorf("deliveries %v, want %v", got, want)
	}
}

// One post in a repo reaches its followers in other repos, each woken by
// its own row's level, and its workers by their work rows.
func TestFanOutAcrossRepos(t *testing.T) {
	tf := newFile(t, nil)
	poster := agent(t, tf, "poster", "/workspace/lib")
	worker := agent(t, tf, "worker", "/workspace/lib")
	app := agent(t, tf, "app", "/workspace/app")
	web := agent(t, tf, "web", "/workspace/web")
	cli := agent(t, tf, "cli", "/workspace/cli")
	follow(t, tf, pathFollow(app.ID, "/workspace/lib", rule.LevelAll))
	follow(t, tf, pathFollow(web.ID, "/workspace/lib", rule.LevelTasks))
	follow(t, tf, pathFollow(cli.ID, "/workspace/lib", rule.LevelMentions))
	p := post(t, tf, root(poster.ID, at("/workspace/lib"), rule.WakeNames, "cli"))
	want := map[ids.Identity]bool{worker.ID: false, app.ID: true, web.ID: false, cli.ID: true}
	if got := woken(t, tf, p.Message.Ref()); !maps.Equal(got, want) {
		t.Errorf("deliveries %v, want %v", got, want)
	}
}
