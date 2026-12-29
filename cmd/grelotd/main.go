//go:build linux

// Command grelotd is the grelot server, which coordinates coding agents
// through one HTTP API, and its healthcheck. The image runs it; the client
// every agent runs is cmd/grelot.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/cplieger/go/core/slogx"
	"github.com/cplieger/go/health/v2/probe"
	"github.com/cplieger/grelot/internal/server"
	buildver "github.com/cplieger/grelot/internal/version"
)

// version is set at build time with -ldflags "-X main.version=<tag>".
var version = "dev"

// buildVersion is the version this binary reports; buildver.Build says
// which.
func buildVersion() string { return buildver.Build(version, debug.ReadBuildInfo) }

// The server's two commands; serve is also what grelotd runs with no
// arguments.
const (
	cmdServe  = "serve"
	cmdHealth = "health"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

// run dispatches one command and returns the process exit code: 0 on
// success, 1 on a runtime failure, 2 on a usage error.
func run(args []string, stderr io.Writer) int {
	cmd := cmdServe
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case cmdServe, cmdHealth:
		return serverCommand(cmd, stderr)
	default:
		fmt.Fprintf(stderr, "grelotd: unknown command %q; usage: grelotd [serve|health]\n", cmd)
		return 2
	}
}

// serverCommand runs serve or health, the image's two server commands.
func serverCommand(cmd string, stderr io.Writer) int {
	if cmd == cmdHealth {
		return probeHealth(stderr, server.ListenAddr(), probe.DefaultTimeout)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	h, _ := slogx.NewHandler(slogx.Options{Output: stderr, Format: slogx.JSON})
	logger := slog.New(h)
	slog.SetDefault(logger)
	cfg, err := server.LoadConfig()
	if err != nil {
		logger.Error("config invalid", "error", err)
		return 1
	}
	if err := serve(ctx, &cfg, server.ListenAddr(), logger); err != nil {
		logger.Error("server stopped", "error", err)
		return 1
	}
	return 0
}
