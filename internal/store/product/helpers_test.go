package product

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2"
)

// skipUnsupported skips the test on a system bolttable opens no store on,
// so the macOS and Windows legs skip and Linux runs every store test.
func skipUnsupported(t *testing.T, err error) {
	t.Helper()
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skipf("bolttable opens no store here: %v", err)
	}
}

// testFile is a product file under t.TempDir() and what its options
// recorded.
type testFile struct {
	*File
	path  string
	log   *syncBuffer
	fatal *fatalCount
	clock *testClock
}

// newFile creates a product file under t.TempDir(), closed at cleanup;
// wrap, when not nil, sets bolttabletest's faults.
func newFile(t *testing.T, wrap func(bolttable.Options) bolttable.Options) *testFile {
	t.Helper()
	tf := &testFile{path: filepath.Join(t.TempDir(), "grelot.db"), log: &syncBuffer{}, fatal: &fatalCount{}, clock: &testClock{at: testStart}}
	f, err := create(t.Context(), tf.path, tf.options(), wrap)
	skipUnsupported(t, err)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	tf.File = f
	t.Cleanup(func() { tf.close(t) })
	return tf
}

func (tf *testFile) options() Options {
	return Options{
		Logger: slog.New(slog.NewJSONHandler(tf.log, nil)),
		Build:  "test",
		Now:    tf.clock.now,
		Fatal:  tf.fatal.call,
	}
}

// close closes the file, which a fenced open answers with its fence.
func (tf *testFile) close(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 10*time.Second)
	defer cancel()
	if err := tf.Close(ctx); err != nil && !errors.Is(err, bolttable.ErrWriteFenced) {
		t.Errorf("Close: %v", err)
	}
}

// syncBuffer is a log destination safe for the store's goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// fatalCount counts Options.Fatal calls in place of an exit.
type fatalCount struct {
	mu sync.Mutex
	n  int
}

func (c *fatalCount) call(error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
}

func (c *fatalCount) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// testStart is every test file's clock at its creation.
var testStart = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

// testClock is a file's clock, moved by the test.
type testClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// reopen closes the file and opens it again from its path, as a restart
// does.
func (tf *testFile) reopen(t *testing.T) {
	t.Helper()
	tf.close(t)
	f, err := Open(t.Context(), tf.path, tf.options())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	tf.File = f
}
