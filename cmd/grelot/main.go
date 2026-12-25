// Command grelot is grelot's client, the command every coding agent runs to
// talk to the grelot server. The server is grelotd, which the image runs.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"

	"github.com/cplieger/grelot/v2/internal/cli"
	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/proctree"
	"github.com/cplieger/grelot/v2/internal/provider"
	buildver "github.com/cplieger/grelot/v2/internal/version"
	"github.com/cplieger/grelot/v2/internal/where"
	"github.com/cplieger/grelot/v2/providers"
)

// version is set at build time with -ldflags "-X main.version=<tag>".
var version = "dev"

// buildVersion is the version this binary reports; buildver.Build says
// which.
func buildVersion() string { return buildver.Build(version, debug.ReadBuildInfo) }

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run dispatches one subcommand and returns the process exit code: 0 on
// success, 1 on a runtime failure, 2 on a usage error. A bare grelot is a
// usage error, answered before any config or provider file is read.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "grelot: name a command: grelot help lists them")
		return 2
	}
	switch args[0] {
	case "serve", "health":
		// The server's two commands belong to grelotd since the split; the
		// answer is the one the Windows client gave before it.
		fmt.Fprintf(stderr, "grelot %s: the server is grelotd, in the image ghcr.io/cplieger/grelot; this program is the client\n", args[0])
		return 1
	case "provider":
		return providerCommand(args[1:], stderr)
	default:
		return clientCommand(args, stdout, stderr)
	}
}

// clientCommand runs one of the client's verbs in this process's
// environment.
func clientCommand(args []string, stdout, stderr io.Writer) int {
	configDir, err := os.UserConfigDir()
	if err != nil {
		fmt.Fprintf(stderr, "grelot cannot find the user config dir: %v; set HOME, or XDG_CONFIG_HOME on Linux\n", err)
		return 1
	}
	set, err := provider.LoadSet(providers.FS, os.DirFS(filepath.Join(client.Dir(configDir), "providers")))
	if err != nil {
		fmt.Fprintf(stderr, "grelot: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	reported := buildVersion()
	return cli.Run(ctx, &cli.Env{
		Stdin: os.Stdin, StdinPiped: piped(os.Stdin), Stdout: stdout, Stderr: stderr,
		Lookup: os.LookupEnv, Hostname: os.Hostname, Getwd: os.Getwd, Home: os.UserHomeDir,
		Machine: where.Machine, InContainer: where.InContainer,
		Providers: set, Processes: proctree.System(),
		ConfigDir: configDir, Version: buildver.Wire(reported), Build: reported, PID: os.Getpid(),
		CatchPipe: catchPipe,
	}, args)
}

// catchPipe notifies SIGPIPE, so a write to a closed stdout or stderr fails
// with EPIPE instead of killing the process (os/signal, "SIGPIPE"), until
// release stops it. Notify, unlike Ignore, does not pass an ignored SIGPIPE
// on to the commands grelot starts.
func catchPipe() (release func()) {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGPIPE)
	return func() { signal.Stop(c) }
}

// piped reports that f is not a terminal, so that a command may read it.
func piped(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice == 0
}
