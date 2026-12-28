package cli

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/hook"
	"github.com/cplieger/grelot/internal/update"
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

// versionLasts bounds the one call of grelot version: a person waits for it.
const versionLasts = 5 * time.Second

// version is grelot version: what this program is, and what the server is. Every line before
// the one about the server is this program's own: grelot update passes them on.
func (r *run) version(ctx context.Context, args []string) error {
	if _, err := r.parse(r.flags(), args, 0); err != nil {
		return err
	}
	server, err := r.serverVersion(ctx)
	if r.asJSON {
		return r.outJSON(map[string]string{"client": r.Version, "client_api": wire.Version, "server": server.App, "server_api": server.API})
	}
	r.out.say("grelot client %s", r.Version)
	r.hookFileNotes()
	if err != nil {
		r.out.say("grelot server unknown: %s", err)
		return nil
	}
	r.out.say("grelot server %s", server.App)
	if server.API != "" && !client.Fits(server.API) {
		r.out.say("The two do not fit together (the API is %s here and %s there): `grelot update`", wire.Version, server.API)
	}
	return nil
}

type serverVersion struct {
	API string `json:"api"`
	App string `json:"app"`
}

func (r *run) serverVersion(ctx context.Context) (got serverVersion, err error) {
	cfg, err := r.config()
	if err != nil {
		return got, err
	}
	a, err := client.NewAPI(cfg, r.Lookup)
	if err != nil {
		return got, err
	}
	a.Once = true
	c := get("/api/version")
	c.Timeout = versionLasts
	_, err = a.Do(ctx, c, &got)
	return got, err
}

// hookFileNotes says which hook files of this tool are older than the program. They ran on
// this machine lately.
func (r *run) hookFileNotes() {
	if _, err := r.provider(); err != nil {
		return
	}
	marks := hook.ReadMarks(r.ConfigDir, r.Now)
	for have := range r.prov.Hooks.Version {
		if marks.Has(markHookFile, hookFileKey(r.prov.Name, have)) {
			r.out.say("%s", hookFileLine(r.prov, have))
		}
	}
}

// update is grelot update: it puts the program of the server's version in the place of this
// one. It runs only when somebody asks for it, and touches no hook file.
func (r *run) update(ctx context.Context, args []string) error {
	fs := r.flags()
	check, downgrade := fs.Bool("check", false, ""), fs.Bool("downgrade", false, "")
	if _, err := r.parse(fs, args, 0); err != nil {
		return err
	}
	cfg, err := r.config()
	if err != nil {
		return err
	}
	rt, err := client.Transport(r.Lookup)
	if err != nil {
		return err
	}
	target, err := update.Discover(ctx, rt, cfg.Server)
	if err != nil {
		return err
	}
	plan, err := update.Decide(r.Version, target, *downgrade)
	if err != nil {
		return err
	}
	says := []string{fmt.Sprintf("grelot %s fits the server's %s: there is nothing to do.", r.Version, target)}
	switch {
	case plan.Installs() && *check:
		says[0] = fmt.Sprintf("This is grelot %s, and the server is %s: `grelot update` installs that.", r.Version, target)
	case plan.Installs():
		more, err := r.install(ctx, plan, update.Updater{Transport: rt})
		if err != nil {
			return err
		}
		says = append([]string{fmt.Sprintf("grelot %s is there in the place of %s.", target, r.Version)}, more...)
	}
	if r.asJSON {
		return r.outJSON(map[string]any{"client": r.Version, "server": target, "installed": plan.Installs() && !*check, "says": says})
	}
	for _, l := range says {
		r.out.say("%s", l)
	}
	return nil
}

func (r *run) install(ctx context.Context, plan update.Plan, u update.Updater) ([]string, error) {
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return nil, fmt.Errorf("grelot cannot find its own program: %w", err)
	}
	u.Release, u.LookPath, u.Command, u.Out = update.Release, exec.LookPath, exec.CommandContext, r.errs.w
	u.Exe, u.GOOS, u.GOARCH, u.PID, u.Rename, u.Now = exe, runtime.GOOS, runtime.GOARCH, os.Getpid(), os.Rename, time.Now
	return u.Install(ctx, plan)
}
