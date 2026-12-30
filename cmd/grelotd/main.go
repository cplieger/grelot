//go:build linux

// Command grelotd is the grelot server, where agents on all machines talk. The program
// that each agent runs is cmd/grelot.
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/cplieger/go/core/envx"
	"github.com/cplieger/go/core/slogx"
	"github.com/cplieger/go/health/v2/probe"
	buildver "github.com/cplieger/grelot/internal/version"
)

// version is set by the build with -ldflags "-X main.version=<tag>".
var version = "dev"

const usage = `usage: grelotd [serve | health | version]

  serve    answers the agents, also without a word
  health   asks the running server whether it is well
  version  prints the version
`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// run runs a command. It ends with 0, with 1 when that failed and with 2 when there is no
// such command.
func run(args []string, stdout, stderr io.Writer) int {
	word := "serve"
	if len(args) > 0 {
		word = args[0]
	}
	if len(args) > 1 {
		word = ""
	}
	switch word {
	case "serve":
		return serveUntilStopped(stderr)
	case "health":
		log.SetOutput(io.Discard) // net/http would write what the port sent
		return probe.CheckSetting(stderr, probe.DefaultTimeout, keyOps.String(), opsAddr(), "/healthz")
	case "version":
		fmt.Fprintln(stdout, buildver.Build(version, debug.ReadBuildInfo))
		return 0
	}
	fmt.Fprintf(stderr, "grelotd: there is no command %q\n%s", strings.Join(args, " "), usage)
	return 2
}

func serveUntilStopped(stderr io.Writer) int {
	format, known := slogx.ParseFormat(envx.String(keyLogFormat), slogx.JSON)
	slogx.Setup(slogx.Options{Output: stderr, Format: format})
	if !known {
		slog.Warn("config.log_format.unknown", "setting", keyLogFormat.String())
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	c, err := readConfig()
	if err == nil {
		err = serve(ctx, c, buildver.Build(version, debug.ReadBuildInfo))
	}
	if err != nil {
		slog.Error("server.failed", "error", err.Error())
		return 1
	}
	slog.Info("server.stopped")
	return 0
}
