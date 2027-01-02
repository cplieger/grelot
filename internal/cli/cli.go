// Package cli is grelot's command line: it makes the calls of a command, and says in words
// what the server has answered in facts.
package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/cplieger/grelot/internal/proctree"
	"github.com/cplieger/grelot/internal/provider"
)

// Env is what a command reads of the process it runs in.
type Env struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// Lookup reads an environment variable.
	Lookup      func(name string) (string, bool)
	Getwd       func() (string, error)
	Home        func() (string, error)
	Now         func() time.Time
	InContainer func() bool
	Providers   *provider.Set
	Processes   proctree.Table
	// CatchPipe makes a write to a closed pipe fail instead of killing the
	// process until the func it answers runs; nil leaves the default.
	CatchPipe func() (release func())
	// ConfigDir is the user config dir; grelot's files are in its grelot folder.
	ConfigDir string
	Version   string
	PID       int
}

// Exit codes: a refusal or a failure is 1, a command line grelot cannot read is 2.
const (
	exitOK     = 0
	exitFailed = 1
	exitUsage  = 2
)

const (
	cmdHook     = "hook"
	cmdInbox    = "inbox"
	cmdPost     = "post"
	cmdReply    = "reply"
	cmdRegister = "register"
	cmdChange   = "change"
	cmdTake     = "take"
	cmdGive     = "give"
	cmdDone     = "done"
)

// Words that stand for a place, and what a path is called everywhere.
const (
	wordHere     = "here"
	wordEveryone = "everyone"
	wordMine     = "mine"
	wordPath     = "path"
)

var commands = map[string]func(*run, context.Context, []string) error{
	cmdRegister: (*run).register,
	"set":       (*run).set,
	"bye":       (*run).bye,
	"who":       (*run).who,
	cmdInbox:    (*run).inbox,
	"show":      (*run).show,
	cmdPost:     (*run).post,
	cmdReply:    (*run).reply,
	cmdChange:   (*run).change,
	"drop":      (*run).drop,
	cmdTake:     (*run).take,
	cmdGive:     (*run).give,
	cmdDone:     (*run).done,
	"follow":    (*run).follow,
	"watch":     (*run).watch,
	"update":    (*run).update,
	"version":   (*run).version,
	"help":      (*run).help,
	cmdHook:     (*run).hook,
}

// Run runs the command that args names and returns the exit code of the process.
func Run(ctx context.Context, env *Env, args []string) int {
	r := &run{Env: env, release: func() {}, out: &printer{w: env.Stdout}, errs: &printer{w: env.Stderr}}
	defer func() { r.release() }()
	err := r.start(ctx, args)
	if ended, ok := errors.AsType[*exitError](err); ok {
		return ended.code
	}
	if err == nil {
		err = r.out.lost()
	}
	return r.fail(err)
}

// start finds the command. What holds for all of them can stand before it, too.
func (r *run) start(ctx context.Context, args []string) error {
	if len(args) == 1 && args[0] == "--version" {
		args[0] = "version"
	}
	fs := r.flags()
	r.refuseEmpty(fs)
	if err := fs.Parse(args); err != nil {
		return r.unknown(fs, err)
	}
	args = fs.Args()
	if len(args) == 0 {
		return usagef("name a command: `grelot help` lists them")
	}
	r.command, args = args[0], args[1:]
	if r.command == "serve" || r.command == "health" {
		return fmt.Errorf("%s: the server is grelotd, in the image ghcr.io/cplieger/grelot. This is the program of the agents", r.command)
	}
	if r.command == cmdInbox && r.CatchPipe != nil { // nothing else has to know that its reader is gone
		r.release = r.CatchPipe()
	}
	do, ok := commands[r.command]
	if !ok {
		return usagef("there is no such command: `grelot help` lists them")
	}
	return do(r, ctx, args)
}

func (r *run) flags() *flag.FlagSet {
	fs := flag.NewFlagSet(r.command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {} // the manual has them all
	fs.BoolVar(&r.asJSON, "json", r.asJSON, "")
	fs.StringVar(&r.helper, "as", r.helper, "")
	fs.StringVar(&r.providerFlag, "provider", r.providerFlag, "")
	return fs
}

// parse reads the options wherever they stand among args, and returns the rest in order, at
// most this many. What stands behind -- is no option.
func (r *run) parse(fs *flag.FlagSet, args []string, most int) ([]string, error) {
	r.refuseEmpty(fs)
	var rest, literal []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, literal = args[:i], args[i+1:]
	}
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return nil, r.unknown(fs, err)
		}
		if args = fs.Args(); len(args) > 0 {
			rest, args = append(rest, args[0]), args[1:]
		}
	}
	rest = append(rest, literal...)
	if len(rest) > most {
		return nil, usagef("%s is one word too many: put quotes around a text with spaces", rest[most])
	}
	return rest, nil
}

func (r *run) unknown(fs *flag.FlagSet, err error) error {
	if r.empty != "" {
		return usagef("--%s has no value: give it one, or leave it out", r.empty)
	}
	if errors.Is(err, flag.ErrHelp) {
		r.out.text(manual)
		return &exitError{exitOK}
	}
	name, missing := strings.CutPrefix(err.Error(), "flag provided but not defined: -")
	name = strings.TrimPrefix(name, "-")
	if missing {
		return usagef("%s takes no option --%s: `grelot help` lists them", cmp.Or(fs.Name(), "grelot"), name)
	}
	return usagef("%s", err)
}

// given is an option whose value has to be one. An empty one is that of a variable that nobody has set, and to pass over it would do
// something else than was asked for.
type given struct {
	flag.Value
	name string
	r    *run
}

// Set notes the option that has no value.
func (g given) Set(v string) error {
	if strings.TrimFunc(v, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) == "" {
		g.r.empty = g.name
		return errors.New("no value")
	}
	return g.Value.Set(v)
}

// IsBoolFlag is that of the option.
func (g given) IsBoolFlag() bool {
	b, ok := g.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

// refuseEmpty has every option need a value, but for the needs of an item, which an empty one takes away.
func (r *run) refuseEmpty(fs *flag.FlagSet) {
	fs.VisitAll(func(f *flag.Flag) {
		if f.Name != "needs" || r.command != cmdChange {
			f.Value = given{f.Value, f.Name, r}
		}
	})
}

// list is an option that takes several values, with commas between them or given again.
type list []string

func (l *list) String() string { return strings.Join(*l, ",") }

func (l *list) Set(v string) error {
	for p := range strings.SplitSeq(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*l = append(*l, p)
		}
	}
	return nil
}

// span is a length of time as the manual writes it: 10m, 4h, 14d or 2w.
type span time.Duration

func (s *span) String() string { return time.Duration(*s).String() }

func (s *span) Set(v string) error {
	d, err := time.ParseDuration(v)
	for unit, long := range map[string]time.Duration{"d": 24 * time.Hour, "w": 7 * 24 * time.Hour} {
		if n, ok := strings.CutSuffix(v, unit); ok {
			count, nerr := strconv.Atoi(n)
			d, err = time.Duration(count)*long, nerr
			if count > 3650 {
				err = errors.New("too long")
			}
		}
	}
	if err != nil || d <= 0 {
		return errors.New("write a length of time as 10m, 4h or 14d")
	}
	*s = span(d)
	return nil
}

// number is the number of an item, 0 for a word that is none.
func number(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 1 || strings.HasPrefix(s, "+") {
		return 0
	}
	return n
}

type usageError string

func (e usageError) Error() string { return string(e) }

func usagef(format string, args ...any) error { return usageError(fmt.Sprintf(format, args...)) }

// exitError ends a command whose output is already out.
type exitError struct{ code int }

func (e *exitError) Error() string { return "exit " + strconv.Itoa(e.code) }
