// Command grelot is what every coding agent runs to talk to the grelot server. The server is
// cmd/grelotd.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/cplieger/grelot/internal/cli"
	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/proctree"
	"github.com/cplieger/grelot/internal/provider"
	buildver "github.com/cplieger/grelot/internal/version"
	"github.com/cplieger/grelot/internal/where"
	"github.com/cplieger/grelot/providers"
)

// version is set by the build with -ldflags "-X main.version=<tag>".
var version = "dev"

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// run runs one command. It ends with 0, with 1 when that failed and with 2 when grelot
// cannot read it.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "provider" {
		return checkProvider(args[1:], stderr)
	}
	configDir, err := os.UserConfigDir()
	if err != nil {
		fmt.Fprintf(stderr, "grelot: the folder for settings cannot be found: %v. Set HOME, or XDG_CONFIG_HOME on Linux\n", err)
		return 1
	}
	set, err := provider.LoadSet(providers.FS, os.DirFS(filepath.Join(client.Dir(configDir), "providers")))
	if err != nil {
		fmt.Fprintf(stderr, "grelot: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return cli.Run(ctx, &cli.Env{
		Stdin: os.Stdin, Stdout: stdout, Stderr: stderr,
		Lookup: os.LookupEnv, Hostname: os.Hostname, Getwd: os.Getwd, Home: os.UserHomeDir, Now: time.Now,
		InContainer: where.InContainer, Providers: set, Processes: proctree.System(), CatchPipe: catchPipe,
		ConfigDir: configDir, Version: buildver.Build(version, debug.ReadBuildInfo), PID: os.Getpid(),
	}, args)
}

// catchPipe has a write to a closed stdout or stderr fail with EPIPE instead of ending the
// process (os/signal, "SIGPIPE"), until release stops it. Notify, unlike Ignore, does not
// pass an ignored SIGPIPE on to what grelot starts.
func catchPipe() (release func()) {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGPIPE)
	return func() { signal.Stop(c) }
}

// checkProvider is grelot provider check <file>: 0 when the file of a tool is right, 1 with a
// line for each fault.
func checkProvider(args []string, stderr io.Writer) int {
	if len(args) != 2 || args[0] != "check" {
		fmt.Fprintln(stderr, "grelot: usage: grelot provider check <file>")
		return 2
	}
	name, ok := strings.CutSuffix(filepath.Base(args[1]), ".json")
	if !ok {
		fmt.Fprintln(stderr, "grelot: the file of a tool is called <name>.json")
		return 1
	}
	data, err := os.ReadFile(args[1]) //nolint:gosec // the user names the file to check
	if err == nil {
		err = provider.Check(name, data)
	}
	if err != nil {
		fmt.Fprintf(stderr, "grelot: %v\n", err)
		return 1
	}
	return 0
}
