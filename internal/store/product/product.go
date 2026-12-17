// Package product is grelot's product file: the one bolttable store that
// holds its identities, messages, reservations, tasks and projects. Only
// server-side code imports it, since bolttable opens a store on Linux only
// and every other system answers errors.ErrUnsupported.
package product

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/cplieger/bolttable/v2"
)

// partName is the store's part name in bolttable's errors and log lines.
const partName = "product"

// closeWait bounds the drain of a handle an open gives up on.
const closeWait = 10 * time.Second

// Options is what a File is opened with. Every zero value but Build's
// works.
type Options struct {
	// Logger receives the store's log lines; nil is slog.Default().
	Logger *slog.Logger
	// Now is the clock every write's operation reads; nil is time.Now.
	Now func() time.Time
	// Fatal ends the process after a commit whose outcome is unknown, so
	// the restart reads what the file holds; nil exits with status 1.
	Fatal func(error)
	// Build is the app's version, recorded in the file by Create; required.
	Build string
}

// File is one open product file. Its methods are safe for concurrent use.
type File struct {
	live  *bolttable.Live
	log   *slog.Logger
	now   func() time.Time
	fatal func(error)
	id    string
	once  sync.Once
}

// Create makes a new product file at path, with a new FileID, and opens
// it. A path that exists is refused and left untouched.
func Create(ctx context.Context, path string, o Options) (*File, error) {
	return create(ctx, path, o, nil)
}

// Open opens the existing product file at path. It never creates one: a
// missing file answers an error matching fs.ErrNotExist.
func Open(ctx context.Context, path string, o Options) (*File, error) {
	return open(ctx, path, o, nil)
}

// create and open take wrap, which tests use to set bolttabletest's faults
// on the options; nil wraps nothing.
func create(ctx context.Context, path string, o Options, wrap func(bolttable.Options) bolttable.Options) (*File, error) {
	bo := o.bolt(wrap)
	db, err := bolttable.Create(ctx, path, schema, bo, func(tx *bolttable.Tx) error {
		if err := meta.Insert(tx, metaFile, &fileMeta{ID: rand.Text()}); err != nil {
			return err
		}
		return writeUser(tx, o.clock()())
	})
	if err != nil {
		return nil, fmt.Errorf("product: create: %w", err)
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeWait)
	defer cancel()
	if err := db.Close(cctx); err != nil {
		return nil, fmt.Errorf("product: create: %w", err)
	}
	return open(ctx, path, o, wrap)
}

func open(ctx context.Context, path string, o Options, wrap func(bolttable.Options) bolttable.Options) (*File, error) {
	live, err := bolttable.NewLive(ctx, path, schema, o.bolt(wrap))
	if err != nil {
		return nil, fmt.Errorf("product: open: %w", err)
	}
	f := &File{live: live, log: o.logger(), now: o.clock(), fatal: o.Fatal}
	if f.fatal == nil {
		f.fatal = func(error) { os.Exit(1) }
	}
	if oerr := live.Open(ctx); oerr != nil {
		return nil, errors.Join(fmt.Errorf("product: open: %w", oerr), f.abandon(ctx))
	}
	err = live.View(ctx, func(r *bolttable.ReadTx) error {
		m, found, gerr := meta.Get(r, metaFile)
		if gerr != nil {
			return gerr
		}
		if !found || m.ID == "" {
			return errNoFileID
		}
		f.id = m.ID
		return nil
	})
	if err != nil {
		return nil, errors.Join(fmt.Errorf("product: open: %w", err), f.abandon(ctx))
	}
	return f, nil
}

// errNoFileID is a grelot file whose install records lack the FileID
// Create writes, which only a file written outside this package can be.
var errNoFileID = errors.New("the file holds no FileID")

// abandon closes the handle of an open that failed, releasing its lease.
func (f *File) abandon(ctx context.Context) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeWait)
	defer cancel()
	return f.live.Close(cctx)
}

// Close drains the calls in flight and closes the file; ctx must carry a
// deadline. Every later call answers store.ErrUnavailable.
func (f *File) Close(ctx context.Context) error {
	return f.live.Close(ctx)
}

// Healthy reports that the file's writes neither fail nor are fenced, for
// /healthz.
func (f *File) Healthy() bool {
	return f.live.WriteHealth().Healthy()
}

func (o *Options) clock() func() time.Time {
	if o.Now == nil {
		return time.Now
	}
	return o.Now
}

func (o *Options) logger() *slog.Logger {
	if o.Logger == nil {
		return slog.Default()
	}
	return o.Logger
}

func (o *Options) bolt(wrap func(bolttable.Options) bolttable.Options) bolttable.Options {
	bo := bolttable.Options{Logger: o.logger(), Name: partName, Build: o.Build}
	if wrap != nil {
		bo = wrap(bo)
	}
	return bo
}
