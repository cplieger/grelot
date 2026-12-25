package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/hook"
	"github.com/cplieger/grelot/v2/internal/proctree"
	"github.com/cplieger/grelot/v2/internal/update"
)

// update installs the client of the version the server names: grelot
// update [--check] [--downgrade]. It runs only when a person asks, never
// from a hook, and changes no hook file: it prints the note for each
// hook file of the detected host older than its provider file asks for.
func (r *run) update(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	check := fs.Bool("check", false, "")
	downgrade := fs.Bool("downgrade", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usagef(r.verb, "grelot update takes no arguments")
	}
	target, err := r.updateTarget(ctx)
	if err != nil {
		return err
	}
	plan, err := update.Decide(r.Version, target, *downgrade)
	switch {
	case err != nil:
		return err
	case !plan.Installs() && plan.Current == plan.Target():
		fmt.Fprintln(r.Stdout, "grelot "+safe(target)+" is the server's version: nothing to update")
	case !plan.Installs():
		fmt.Fprintln(r.Stdout, "grelot "+safe(r.Version)+" is the release of the server's "+safe(target)+": nothing to update")
	case *check:
		how := "grelot update"
		if plan.Downgrade {
			how += " --downgrade"
		}
		fmt.Fprintln(r.Stdout, "this client is "+safe(r.Version)+" and the server "+safe(target)+": run "+how+" to install "+safe(target))
	default:
		return r.install(ctx, plan)
	}
	r.printHookFileNotes()
	return nil
}

// updateTarget is the version the server names on GET /api/version, which
// needs only the config's server, or, when that route names none to this
// client, on GET /v1/version with the config's token: on its answer, or on
// the 426 refusing this client, which names the server's version too. Any
// other answer is named by its status alone.
func (r *run) updateTarget(ctx context.Context) (string, error) {
	settings, err := client.LoadSettings(r.ConfigDir)
	if err != nil {
		return "", err
	}
	rt, err := client.Transport(r.Lookup)
	if err != nil {
		return "", err
	}
	target, err := update.Discover(ctx, rt, settings.Server)
	if !errors.Is(err, update.ErrNotPublic) {
		return target, err
	}
	resp, err := r.serverVersion(ctx)
	switch {
	case resp.Version != "" && (resp.Code == http.StatusOK || resp.Code == http.StatusUpgradeRequired):
		return resp.Version, nil
	case resp.Code != 0:
		return "", fmt.Errorf("the server answered %d to GET /v1/version, so grelot update cannot tell its version", resp.Code)
	}
	return "", err
}

// install replaces this binary with plan's target client, through an
// Updater of this process, then reports it.
func (r *run) install(ctx context.Context, plan update.Plan) error {
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return fmt.Errorf("grelot update cannot find its own binary: %w", err)
	}
	rt, err := client.Transport(r.Lookup)
	if err != nil {
		return err
	}
	return r.installWith(ctx, plan, &update.Updater{
		Transport: rt, Release: update.Release,
		LookPath: exec.LookPath, Command: exec.CommandContext, Out: r.Stdout,
		Exe: exe, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, PID: os.Getpid(),
		Rename: os.Rename, Now: time.Now,
	})
}

// installWith installs plan's target with u, then prints what the new
// client's grelot version, run with this command's --provider, reports of
// its own: proof that it runs, and its hook-file notes.
func (r *run) installWith(ctx context.Context, plan update.Plan, u *update.Updater) error {
	if err := u.Install(ctx, plan); err != nil {
		return err
	}
	var globals []string
	if r.providerFlag != "" {
		globals = []string{"--provider", r.providerFlag}
	}
	installed := "grelot " + safe(plan.Target()) + " is installed in place of " + safe(plan.Current)
	lines, ok := u.Verify(ctx, plan.Target(), globals...)
	if !ok {
		fmt.Fprintln(r.Stdout, installed+", but its grelot version did not confirm it: check both with grelot version")
		return nil
	}
	fmt.Fprintln(r.Stdout, installed)
	for _, line := range lines {
		fmt.Fprintln(r.Stdout, line)
	}
	return nil
}

// printHookFileNotes prints hookFileLine for each hook file of the
// detected host, older than its provider file asks for, that ran on this
// machine within the marks' life; with no host detected, or no client
// config to read, it prints none. It chooses the host as every command
// does but reads no token, so a token that would not load hides no note.
func (r *run) printHookFileNotes() {
	settings, err := client.LoadSettings(r.ConfigDir)
	if err != nil {
		return
	}
	p, err := client.Choose(r.Providers, r.providerFlag, settings.Provider, client.Shell{Lookup: r.Lookup, Ancestors: proctree.Names(r.tree())})
	if err != nil {
		return
	}
	marks := hook.ReadMarks(r.ConfigDir, r.now)
	for have := range p.Hooks.Version {
		if marks.Has(markHookFile, hookFileKey(p.Name, have)) {
			fmt.Fprintln(r.Stdout, hookFileLine(p, have))
		}
	}
}
