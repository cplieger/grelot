//go:build linux

// Command grelotd is the grelot server, where agents on all machines talk. The program
// that each agent runs is cmd/grelot.
package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cplieger/go/core/envx"
	"github.com/cplieger/go/core/lifecycle"
	"github.com/cplieger/go/core/memlimit"
	"github.com/cplieger/go/core/slogx"
	"github.com/cplieger/go/health/v2/probe"
	"github.com/cplieger/go/measure/v3"
	"github.com/cplieger/go/sqlitestore"
	buildver "github.com/cplieger/grelot/internal/version"
)

// version is set by the build with -ldflags "-X main.version=<tag>".
var version = "dev"

const usage = `usage: grelotd [health | version | help [<command>] | admin ... | store ... | reset messages]

  Without a command it is the server and answers the agents.

  health          asks the running server whether it is well
  version         prints the version
  help <command>  explains a command
  admin           lists what you can do on the server when nobody can sign in, and makes a key without a browser
  store help      lists what you can do with the store and its backups while the server is stopped
  reset messages  ends all talk and all names, after a backup, and keeps work, documents and the
                  questions to you
`

const (
	wordHealth  = "health"
	wordVersion = "version"
	wordHelp    = "help"
	wordStore   = "store"
	wordReset   = "reset"
	wordAdmin   = "admin"
)

// helpOf explains each command. That of the store explains itself.
var helpOf = map[string]string{
	wordHealth: `usage: grelotd health

  Asks the server in this container, at OPS_LISTEN_ADDR, whether it is well. It ends with 0 when it is,
  and with 1 and the reason when it is not or gives no answer within 9 seconds. The image runs it as its health check.
`,
	wordAdmin: `usage: grelotd admin <command>

  Asks the running server for one of the commands that "grelotd admin" lists: a code for the first sign-in, a temporary
  password, a second factor that is lost, a key for a machine, or another address. Run it as the user of the server.
`,
	wordVersion: "usage: grelotd version\n\n  Prints the version of this program.\n",
	wordHelp:    usage,
	wordReset: `usage: grelotd reset messages

  It makes a backup, and then ends all messages and all names, while the server runs or without it. Work, documents and
  the questions to you stay, with what you said in them. After that nobody has the unfinished work, and every agent
  registers again.
  "grelotd store restore" takes the backup back.
`,
}

// built is the version of this program: what its image says, or else what was built in.
func built() string {
	return cmp.Or(envx.String(keyBuild), buildver.Build(version, debug.ReadBuildInfo))
}

func main() {
	memlimit.Set(memlimit.Config{Beside: 2 * sqlitestore.MemoryPerFile}) // the store and the accounts
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// noCommand does not say the word again: it can be a secret in the wrong place, and the log of the container keeps it.
const noCommand = "grelotd: there is no such command\n"

// healthWait is more than the library gives: a slow server has had ten seconds in this image so far, one of them to start the command.
const healthWait = 9 * time.Second

const (
	exitUnknown = 2  // there is no such command
	exitUsage   = 64 // EX_USAGE of sysexits.h
)

// run runs a command, and the server without one. It ends with 0, with 1 when that failed, and with 2 when there is no such command.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return serveUntilStopped(stderr)
	}
	word, rest := args[0], args[1:]
	switch {
	case word == "serve":
		fmt.Fprint(stderr, "grelotd: grelotd starts without a word: take `serve` out of `command:`\n")
		return exitUsage
	case word == wordStore || word == wordReset:
		return storeCommand(word, rest, built(), stdout, stderr)
	case word == wordAdmin:
		return adminCommand(rest, stdout, stderr)
	case word == wordHelp && len(rest) <= 1 && helps(append(rest, word)[0], stdout, stderr):
		return 0
	case word == wordHealth && len(rest) == 0:
		log.SetOutput(io.Discard) // net/http would write what the port sent
		return probe.CheckSetting(stderr, healthWait, keyOps.String(), opsAddr(), "/healthz")
	case word == wordVersion && len(rest) == 0:
		fmt.Fprintln(stdout, built())
		return 0
	}
	fmt.Fprint(stderr, noCommand+usage)
	return exitUnknown
}

// helps explains a command, if there is one of that name.
func helps(word string, stdout, stderr io.Writer) bool {
	if word == wordStore {
		return storeCommand(wordStore, []string{wordHelp}, version, stdout, stderr) == 0
	}
	fmt.Fprint(stdout, helpOf[word])
	return helpOf[word] != ""
}

func serveUntilStopped(stderr io.Writer) int {
	format, known := slogx.ParseFormat(envx.String(keyLogFormat), slogx.JSON)
	var errs atomic.Pointer[measure.LabeledCounter] // a counter goes into the figures of one start alone
	errs.Store(measure.NewErrorsLogged())
	level := slogx.Setup(slogx.Options{Output: stderr, Format: format, Errors: func(event string) { errs.Load().Inc(event) }})
	if !known {
		slog.Warn("config.log_format.unknown", "setting", keyLogFormat.String())
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	lifecycle.Begin(nil, "grelot", built())
	stage := stageStart
	c, err := readConfig()
	c.level = level
	if err == nil {
		for again := true; again; {
			c.errors = measure.NewErrorsLogged()
			errs.Store(c.errors)
			again, stage, err = serve(ctx, c, built())
		}
	}
	if err != nil {
		slog.Error("server.failed", "stage", stage, "error", err.Error())
		return 1
	}
	slog.Info("server.stopped")
	return 0
}
