//go:build linux

// Command grelotd is the grelot server.
//
//	grelotd                      serves until it is told to stop
//	grelotd calls                lists the calls
//	grelotd call keys.make '...' runs one as the server itself
//	grelotd -generate            writes openapi.json, when it is built
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cplieger/access/door"
	"github.com/cplieger/access/rights"
	"github.com/cplieger/go/api"
	apiserve "github.com/cplieger/go/api/serve"
	"github.com/cplieger/go/core/envx"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/core/slogx"
	"github.com/cplieger/go/process/command"
	"github.com/cplieger/go/process/measure"

	"github.com/cplieger/grelot/v2/internal/serve"
	"github.com/cplieger/grelot/v2/internal/talk"
)

//go:generate go run . -generate

// description is what -generate wrote.
//
//go:embed openapi.json
var description []byte

// version is set when a release is built.
var version = "dev"

// apiVersion is the version of the calls; api.Compare says what it must be.
const apiVersion = "2.0"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	args := os.Args[1:]
	switch {
	case len(args) == 0:
		if err := run(ctx); err != nil {
			slog.Error("grelot ends", "error", err)
			os.Exit(1)
		}
	case args[0] == "-generate":
		if err := generate(ctx); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	default:
		data := envx.New(os.LookupEnv).String("DATA_DIR", "/data")
		os.Exit(command.Run(ctx, command.Env{In: os.Stdin, Out: os.Stdout, Err: os.Stderr, Describe: description, Socket: socketOf(data)}, args))
	}
}

func socketOf(data string) string { return filepath.Join(data, "run", "grelot.sock") }

// settings are the few things the server must know before it can ask its
// store.
type settings struct {
	data, https, plain, ops   string
	public, proxies, home     []string
	proxySecret, level, style string
}

func readSettings() (settings, error) {
	env := envx.New(os.LookupEnv)
	list := func(name string) []string {
		return strings.FieldsFunc(env.String(name, ""), func(r rune) bool { return r == ',' || r == ' ' })
	}
	s := settings{
		data: env.String("DATA_DIR", "/data"), https: env.String("HTTPS_ADDR", ":9743"), plain: env.String("HTTP_ADDR", ":9737"),
		ops: env.String("OPS_ADDR", "127.0.0.1:9790"), public: list("PUBLIC_URLS"), proxies: list("PROXIES"), home: list("HOME_NETWORKS"),
		level: env.String("LOG_LEVEL", "info"), style: env.String("LOG_FORMAT", "text"),
	}
	if _, set := os.LookupEnv("PROXY_SECRET"); set || os.Getenv("PROXY_SECRET_FILE") != "" {
		s.proxySecret = env.Secret("PROXY_SECRET").Reveal()
	}
	return s, env.Err()
}

// app is the server with its files open.
type app struct {
	talk *talk.Talk
	door *door.Door
	api  *api.API
}

// open opens the files in data and puts the calls together. text describes
// them.
func open(ctx context.Context, data string, seal *sealed.Sealer, site string, text []byte) (a *app, err error) {
	a = &app{}
	defer func() {
		if err != nil {
			err = errors.Join(err, a.close())
		}
	}()
	if a.door, err = door.Open(ctx, door.Options{
		Path: filepath.Join(data, "accounts.db"), App: "grelot", Site: site, Sealer: seal, Log: slog.Default(),
		Permissions: []rights.Permission{{Name: serve.Speak, About: serve.SpeakAbout}},
	}); err != nil {
		return a, err
	}
	if a.talk, err = talk.Open(ctx, filepath.Join(data, "grelot.db"), func() time.Duration { return 72 * time.Hour }); err != nil {
		return a, err
	}
	s := &serve.Server{Talk: a.talk, Version: version}
	a.api, err = api.New(api.Config{
		Title: "grelot", Version: apiVersion, Description: text,
		Permissions: a.door.Permissions(), Calls: append(a.door.Calls(), s.Calls()...),
		Guard: a.door.Guard, GuardCodes: door.GuardCodes(), FieldCodes: door.FieldCodes(),
		Translate: []func(error) *api.Error{serve.Translate}, Log: slog.Default(),
		Update: "Run grelot update.",
	})
	return a, err
}

func (a *app) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var err error
	if a.talk != nil {
		err = a.talk.DB.Close(ctx)
	}
	if a.door != nil {
		err = errors.Join(err, a.door.Close())
	}
	return err
}

func run(ctx context.Context) (err error) {
	s, err := readSettings()
	if err != nil {
		return err
	}
	if _, err := slogx.Setup(s.level, s.style); err != nil {
		return err
	}
	for _, dir := range []string{"key", "run"} {
		if err := os.MkdirAll(filepath.Join(s.data, dir), 0o700); err != nil {
			return err
		}
	}
	key, err := sealed.CreateKeyFile(filepath.Join(s.data, "key", "grelot.key"))
	if err != nil {
		return err
	}
	site := ""
	if len(s.public) > 0 {
		site = s.public[0]
	}
	a, err := open(ctx, s.data, key.Sealer(), site, description)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, a.close()) }()

	numbers := measure.New("grelot", version, slog.Default())
	srv, err := apiserve.Open(ctx, a.api, apiserve.Config{
		Name: "grelot", Data: s.data, HTTPS: s.https, Plain: s.plain, Ops: s.ops, PublicURLs: s.public, Proxies: s.proxies,
		ProxySecret: s.proxySecret, Home: s.home, Cookies: a.door.Cookies(), Count: numbers.Requests(), Metrics: numbers,
		Ready: a.talk.DB.Err, Log: slog.Default(),
	})
	if err != nil {
		return err
	}
	slog.Info("grelot serves", "version", version, "https", srv.HTTPS.String(), "http", srv.Plain.String(), "ops", srv.Ops.String())
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var side sync.WaitGroup
	defer side.Wait()
	defer stop()
	side.Go(func() { closeVotes(ctx, a.talk) })
	side.Go(func() {
		if err := command.Serve(ctx, socketOf(s.data), a.api.For(a.door.ServerGuard), slog.Default()); err != nil {
			slog.Error("the server's own commands do not work", "error", err)
		}
	})
	return srv.Run()
}

// closeVotes ends the votes whose time is over, within half a minute.
func closeVotes(ctx context.Context, t *talk.Talk) {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		if _, err := t.CloseVotes(ctx); err != nil && ctx.Err() == nil {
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
	dir, err := os.MkdirTemp("", "grelot")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	a, err := open(ctx, dir, sealed.NewEphemeral(), "", nil)
	if err != nil {
		return err
	}
	defer func() { _ = a.close() }()
	text, _, err := a.api.Generate()
	if err != nil {
		return err
	}
	return os.WriteFile("openapi.json", text, fs.FileMode(0o644)) //nolint:gosec // a public file of the source tree
}
