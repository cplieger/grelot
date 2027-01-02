package cli

import (
	"context"
	_ "embed"
	"fmt"
	"net/http"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/hook"
	"github.com/cplieger/grelot/internal/update"
	"github.com/cplieger/grelot/internal/version"
	"github.com/cplieger/grelot/internal/wire"
)

// manual is grelot help: the whole of version 2, also what is still to come.
//
//go:embed manual.md
var manual string

// help is grelot help: it prints the manual, whatever stands behind it.
func (r *run) help(_ context.Context, args []string) error {
	if _, err := r.parse(r.flags(), args, 1); err != nil {
		return err
	}
	if r.asJSON {
		return r.outJSON(map[string]string{"help": manual})
	}
	r.out.text(manual)
	return nil
}

// version is grelot version: what this program is, and what the server is. Every line before
// the one about the server is this program's own: grelot update passes them on.
func (r *run) version(ctx context.Context, args []string) error {
	if _, err := r.parse(r.flags(), args, 0); err != nil {
		return err
	}
	server, _, err := r.discover(ctx)
	var keeps *keeping
	if err == nil {
		keeps = r.keeping(ctx)
	}
	if r.asJSON {
		says := map[string]any{"client": r.Version, "client_api": wire.Version, "server": server.App, "server_api": server.API}
		if keeps != nil {
			says["keeping"] = keeps
		}
		return r.outJSON(says)
	}
	r.out.say("grelot client %s", r.Version)
	for _, note := range r.hookFileNotes() {
		r.out.say("%s", note)
	}
	if err != nil {
		r.out.say("grelot server unknown: %s", err)
		return nil
	}
	r.out.say("grelot server %s", server.App)
	if keeps != nil {
		r.out.say("%s", keeps)
	}
	switch {
	case server.API != "" && !client.Fits(server.API):
		r.out.say("The two do not fit together (the API is %s here and %s there): `grelot update`", wire.Version, server.API)
	case r.Version != server.App && version.SkewOf(r.Version, server.App) != version.InStep:
		r.out.say("They are of different builds: `grelot update --check` says what to do.")
	}
	return nil
}

// keeping is how long things stay on the server, by its settings.
type keeping struct {
	Message  int64  `json:"message_days"`
	Everyone int64  `json:"everyone_days"`
	Work     int64  `json:"work_days"`
	Record   *int64 `json:"record_days"`
	Version  int64  `json:"version_days"`
	Name     int64  `json:"name_hours"`
	Waits    int64  `json:"name_waits_days"`
}

func (k *keeping) String() string {
	record := "for ever"
	if k.Record != nil {
		record = "for " + count(int(*k.Record), "day")
	}
	return fmt.Sprintf("There a message stays for %s after its last word, one to everyone for %s, finished work for %s and its line %s, an older version for %s, and a name for %s without a sign of its agent. One that has ended can come back for %s.",
		count(int(k.Message), "day"), count(int(k.Everyone), "day"), count(int(k.Work), "day"), record, count(int(k.Version), "day"), count(int(k.Name), "hour"), count(int(k.Waits), "day"))
}

// keeping asks the server, and gives none when it does not say it, as without a key.
func (r *run) keeping(ctx context.Context) *keeping {
	c := get("/api/settings/keeping")
	c.Passive, c.Timeout = true, askRoot
	var got struct {
		Value keeping `json:"value"`
	}
	if _, err := r.ask(ctx, c, &got); err != nil {
		return nil
	}
	return &got.Value
}

// discover asks the server which version it is, and gives the way on which it was asked.
func (r *run) discover(ctx context.Context) (server update.Server, rt *http.Transport, err error) {
	cfg, err := r.settings()
	if err == nil {
		rt, err = client.Transport(r.Lookup)
	}
	if err == nil {
		server, err = update.Discover(ctx, rt, cfg.Server)
	}
	return server, rt, err
}

// hookFileNotes says which hook files of this tool are older than the program. They ran on
// this machine lately.
func (r *run) hookFileNotes() (notes []string) {
	if _, err := r.provider(); err != nil {
		return nil
	}
	marks := hook.ReadMarks(r.ConfigDir, r.Now)
	for have := range r.prov.Hooks.Version {
		if marks.Has(markHookFile, hookFileKey(r.prov.Name, have)) {
			notes = append(notes, hookFileLine(r.prov, have))
		}
	}
	return notes
}

// update is grelot update: it puts the program of the server's version in the place of this
// one. It runs only when somebody asks for it, and touches no hook file.
func (r *run) update(ctx context.Context, args []string) error {
	fs := r.flags()
	check, downgrade := fs.Bool("check", false, ""), fs.Bool("downgrade", false, "")
	if _, err := r.parse(fs, args, 0); err != nil {
		return err
	}
	server, rt, err := r.discover(ctx)
	if err != nil {
		return err
	}
	target := server.App
	plan, err := update.Decide(r.Version, target, *downgrade)
	if err != nil {
		return err
	}
	says := []string{fmt.Sprintf("grelot %s fits the server's %s: there is nothing to do.", r.Version, target)}
	switch {
	case plan.Installs() && *check:
		says[0] = fmt.Sprintf("This is grelot %s, and the server is %s: `grelot update` installs that.", r.Version, target)
	case plan.Installs():
		more, err := update.Install(ctx, plan, rt, r.providerFlag)
		if err != nil {
			return err
		}
		says = append([]string{fmt.Sprintf("grelot %s is there in the place of %s.", target, r.Version)}, more...)
	}
	if *check || !plan.Installs() {
		says = append(says, r.hookFileNotes()...)
	}
	if r.asJSON {
		return r.outJSON(map[string]any{"client": r.Version, "server": target, "installed": plan.Installs() && !*check, "says": says})
	}
	for _, l := range says {
		r.out.say("%s", l)
	}
	return nil
}
