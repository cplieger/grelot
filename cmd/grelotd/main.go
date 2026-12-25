//go:build linux

// Command grelotd is the grelot server.
//
//	grelotd                      serves until it is told to stop
//	grelotd calls                lists the calls, and what works while it is stopped
//	grelotd call keys.make '...' runs one as the server itself
//	grelotd health               asks the running server whether it works, for Docker
//	grelotd -generate            writes openapi.json, when it is built
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cplieger/access/door"
	"github.com/cplieger/access/rights"
	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/copies"
	"github.com/cplieger/go/api"
	apiserve "github.com/cplieger/go/api/serve"
	"github.com/cplieger/go/core/envx"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/core/slogx"
	copycalls "github.com/cplieger/go/parts/copies"
	"github.com/cplieger/go/parts/jobs"
	"github.com/cplieger/go/parts/problems"
	settingcalls "github.com/cplieger/go/parts/settings"
	"github.com/cplieger/go/parts/stopped"
	"github.com/cplieger/go/process/command"
	"github.com/cplieger/go/process/health"
	"github.com/cplieger/go/process/job"
	"github.com/cplieger/go/process/measure"
	"github.com/cplieger/go/process/problem"
	"github.com/cplieger/grelot/internal/serve"
	"github.com/cplieger/grelot/internal/talk"
)

//go:generate go run . -generate

// description is what -generate wrote.
//
//go:embed openapi.json
var description []byte

// version is set when a release is built.
var version = "dev"

const (
	app = "grelot"
	// apiVersion is the version of the calls; api.Compare says what it must be.
	apiVersion = "2.0"
	// copyJob makes the daily copy.
	copyJob = "copy"
	// opsAddr serves health and metrics; to scrape them from elsewhere, set
	// OPS_ADDR.
	opsAddr = "127.0.0.1:9790"
)

func main() { os.Exit(start(os.Args[1:])) }

func start(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch {
	case len(args) == 0:
		if err := run(ctx, stop); err != nil {
			if errors.Is(err, bolttable.ErrLocked) {
				err = errors.New("a grelot server has this folder open already; grelotd help lists the commands for it")
			}
			slog.Error("grelot ends", "error", err)
			return 1
		}
	case args[0] == "health":
		return health.Command(ctx, os.Stderr, envx.New(os.LookupEnv).String("OPS_ADDR", opsAddr))
	case args[0] == "-generate":
		if err := generate(ctx); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	default:
		data := folder(envx.New(os.LookupEnv).String("DATA_DIR", "/data"))
		return command.Run(ctx, command.Env{
			In: os.Stdin, Out: os.Stdout, Err: os.Stderr, Describe: description, Socket: data.socket(), Stopped: data.stopped(),
		}, args)
	}
	return 0
}

// folder is where the server keeps everything.
type folder string

func (f folder) in(name ...string) string {
	return filepath.Join(append([]string{string(f)}, name...)...)
}

func (f folder) socket() string   { return f.in("run", "grelot.sock") }
func (f folder) store() string    { return f.in("grelot.db") }
func (f folder) accounts() string { return f.in("accounts.db") }
func (f folder) key() string      { return f.in("key", "grelot.key") }
func (f folder) copies() string   { return f.in("copies") }

// stopped are the commands that need the server stopped.
func (f folder) stopped() []command.Stopped {
	set := &copies.Set{App: app, Folder: f.copies()}
	return []command.Stopped{
		stopped.Restore("restore", "Brings the settings back from a copy; people and keys stay as they are.", set, stopped.File{Name: "grelot.db", Restore: func(ctx context.Context, from string) error {
			_, err := bolttable.Restore(ctx, f.store(), from, talk.Schema, bolttable.Options{Name: app})
			return err
		}}),
		stopped.Restore("restore-accounts", "Brings people and keys back from a copy; all of them sleep until they are woken.", set, stopped.File{Name: "accounts.db", Restore: func(ctx context.Context, from string) error {
			key, err := sealed.OpenKeyFile(f.key())
			if err != nil {
				return err
			}
			return door.RestoreFile(ctx, f.accounts(), from, key.Sealer(), slog.Default())
		}}),
		stopped.GoBack("go-back", "Goes back to the data from before the last update.", f.store()),
		stopped.NewKey("new-key", "Gives the server a new key for its stored secrets.", f.key(), stopped.Sealed{Path: f.accounts(), Change: func(ctx context.Context, both, fresh *sealed.Sealer) error {
			return door.ChangeKey(ctx, f.accounts(), both, fresh, slog.Default())
		}}),
	}
}

// settings are the few things the server must know before it can ask its
// store.
type settings struct {
	data                    folder
	https, plain, ops       string
	public, proxies, home   []string
	proxySecret, level, log string
}

func readSettings() (settings, error) {
	env := envx.New(os.LookupEnv)
	list := func(name string) []string {
		return strings.FieldsFunc(env.String(name, ""), func(r rune) bool { return r == ',' || r == ' ' })
	}
	s := settings{
		data: folder(env.String("DATA_DIR", "/data")), https: env.String("HTTPS_ADDR", ":9743"), plain: env.String("HTTP_ADDR", ":9737"),
		ops: env.String("OPS_ADDR", opsAddr), public: list("PUBLIC_URLS"), proxies: list("PROXIES"), home: list("HOME_NETWORKS"),
		level: env.String("LOG_LEVEL", "info"), log: env.String("LOG_FORMAT", "text"),
	}
	if os.Getenv("PROXY_SECRET") != "" || os.Getenv("PROXY_SECRET_FILE") != "" {
		s.proxySecret = env.Secret("PROXY_SECRET").Reveal()
	}
	return s, env.Err()
}

// server is grelot with its files open.
type server struct {
	talk     *talk.Talk
	door     *door.Door
	api      *api.API
	runner   *job.Runner
	problems *problem.List
}

// permissions are the server's own, beside those door brings.
func permissions() []rights.Permission {
	more := []api.Permission{jobs.Read, jobs.Stop, problems.Read, copycalls.Read, copycalls.Make, copycalls.Restore}
	own := []rights.Permission{
		{Name: serve.Speak, About: serve.SpeakAbout},
		{Name: talk.SettingsRead, About: "See the settings."},
		{Name: talk.SettingsEdit, About: "Change the settings."},
	}
	out := make([]rights.Permission, 0, len(own)+len(more))
	out = append(out, own...)
	for _, p := range more {
		out = append(out, rights.Permission{Name: p.Name, About: p.About, Grave: p.Grave, Fresh: p.Fresh, PeopleOnly: p.PeopleOnly})
	}
	return out
}

// open opens the files in data and puts the calls together. text describes
// them. again ends the server so that the container starts it again.
func open(ctx context.Context, data folder, seal *sealed.Sealer, site string, text []byte, again func()) (s *server, err error) {
	s = &server{}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.close())
		}
	}()
	changes := api.NewChanges(version)
	if s.door, err = door.Open(ctx, door.Options{
		Path: data.accounts(), App: app, Site: site, Sealer: seal, Log: slog.Default(), Permissions: permissions(), Changes: changes,
	}); err != nil {
		return s, err
	}
	if s.talk, err = talk.Open(ctx, data.store()); err != nil {
		return s, err
	}
	set := &copies.Set{App: app, Version: version, Folder: data.copies(), Stores: []copies.Store{{DB: s.talk.DB, Name: "grelot.db"}, s.door.Store()}}
	var jobCalls []api.Call
	if s.runner, jobCalls, err = jobs.New(ctx, job.Config{Store: talk.Jobs.In(s.talk.DB), Kinds: []job.Kind{
		{Name: copyJob, Cadence: job.Daily(3, 40, time.Local).Retry(time.Hour), Work: func(ctx context.Context, _ *job.Run) error {
			_, failed := set.Make(ctx)
			return failed
		}},
	}}, changes); err != nil {
		return s, err
	}
	var problemCalls []api.Call
	s.problems, problemCalls = problems.New(problem.Config{Kinds: []problem.ProblemKind{{Code: apiserve.CallersUnseen, About: apiserve.CallersUnseenAbout}}}, changes)

	copying := copycalls.Config{Set: set, DB: s.talk.DB, Restart: again}
	words := maps.Clone(door.FieldCodes())
	maps.Copy(words, settingcalls.FieldCodes)
	s.api, err = api.New(api.Config{
		Title: app, Version: apiVersion, Description: text, Permissions: s.door.Permissions(),
		Calls: slices.Concat(
			(&serve.Server{Talk: s.talk, Version: version}).Calls(), s.door.Calls(), jobCalls, problemCalls, copycalls.Calls(copying),
			settingcalls.Calls(settingcalls.Config{All: talk.Settings, DB: s.talk.DB, Changes: changes, Copies: &copying}, settingcalls.Of(talk.Messages, talk.SettingsEdit)),
			[]api.Call{jobs.Start(s.runner, copyJob, "/api/copies", copycalls.Make.Name, "Makes a copy of the settings, people and keys now.",
				func(context.Context, struct{}) (string, any, error) { return "", nil, nil })},
		),
		Changes: changes, Guard: s.door.Guard, GuardCodes: door.GuardCodes(), FieldCodes: words,
		Translate: []func(error) *api.Error{serve.Translate}, Log: slog.Default(), Update: "Run grelot update.",
	})
	return s, err
}

func (s *server) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var err error
	if s.talk != nil {
		err = s.talk.DB.Close(ctx)
	}
	if s.door != nil {
		err = errors.Join(err, s.door.Close())
	}
	return err
}

// makeFolders makes the folders in data that the server writes into.
func makeFolders(data folder) error {
	for _, dir := range []string{"key", "run"} {
		if err := os.MkdirAll(data.in(dir), 0o700); err != nil {
			return err
		}
	}
	return nil
}

func run(ctx context.Context, again func()) (err error) {
	set, err := readSettings()
	if err != nil {
		return err
	}
	if _, err = slogx.Setup(set.level, set.log); err != nil {
		return err
	}
	err = makeFolders(set.data)
	if err != nil {
		return err
	}
	key, err := readKey(set.data)
	if err != nil {
		return err
	}
	site := ""
	if len(set.public) > 0 {
		site = set.public[0]
	}
	s, err := open(ctx, set.data, key.Sealer(), site, description, again)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.close()) }()

	numbers := measure.New(app, version, slog.Default())
	s.problems.Numbers(numbers)
	srv, err := apiserve.Open(ctx, s.api, apiserve.Config{
		Name: app, Data: string(set.data), HTTPS: set.https, Plain: set.plain, Ops: set.ops, PublicURLs: set.public, Proxies: set.proxies,
		ProxySecret: set.proxySecret, Home: set.home, Cookies: s.door.Cookies(), Count: numbers.Requests(), Metrics: numbers,
		Ready: s.talk.DB.Err, Log: slog.Default(), Blind: func() { s.problems.Set(apiserve.CallersUnseen, "", nil) },
		Help: map[string]string{"host_not_allowed": "Set PUBLIC_URLS to this address."},
	})
	if err != nil {
		return err
	}
	slog.Info("grelot serves", "version", version, "https", srv.HTTPS.String(), "http", srv.Plain.String(), "ops", srv.Ops.String())
	ctx, stop := context.WithCancel(ctx)
	var side sync.WaitGroup
	defer func() { stop(); side.Wait() }()
	side.Go(func() { s.runner.Run(ctx) })
	side.Go(func() { tidy(ctx, s.talk) })
	side.Go(func() {
		if err := command.Serve(ctx, set.data.socket(), s.api.For(s.door.ServerGuard), slog.Default()); err != nil {
			slog.Error("the server's own commands do not work", "error", err)
		}
	})
	return srv.Run()
}

// readKey opens the key file, and makes one only for a new server: with
// accounts there, a lost key must come back.
func readKey(data folder) (*sealed.KeyFile, error) {
	key, err := sealed.OpenKeyFile(data.key())
	if errors.Is(err, fs.ErrNotExist) {
		if _, none := os.Stat(data.accounts()); errors.Is(none, fs.ErrNotExist) {
			return sealed.CreateKeyFile(data.key())
		}
	}
	return key, err
}

// tidy looks twice a minute for votes that end.
func tidy(ctx context.Context, t *talk.Talk) {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		if err := t.Tidy(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("ending votes", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// generate writes the description beside the source.
func generate(ctx context.Context) error {
	dir, err := os.MkdirTemp("", app)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	s, err := open(ctx, folder(dir), sealed.NewEphemeral(), "", nil, func() {})
	if err != nil {
		return err
	}
	defer func() { _ = s.close() }()
	text, _, err := s.api.Generate()
	if err != nil {
		return err
	}
	return os.WriteFile("openapi.json", text, 0o644) //nolint:gosec // a public file of the source tree
}
