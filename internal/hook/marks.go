package hook

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cplieger/grelot/internal/statefile"
)

// The kinds of mark a hook keeps.
const (
	markReplaced = "replaced"
	// MarkHostHooked is a hook run of a host on this machine, keyed by the
	// provider's name, and MarkSessionHooked one of a session, keyed by the
	// session as the CLI sends it (<provider>:<id>).
	MarkHostHooked    = "hooks"
	MarkSessionHooked = "hooked"
	// MarkParent holds, for the session of a helper, the one of the agent it helps.
	MarkParent = "parent"
	// MarkFollow is said for an item that a session was told how to follow, keyed by both.
	MarkFollow = "follow"
)

// markLife is how long a mark is kept after it was last set; a session
// idle for that long is not resumed into the same hook state.
const markLife = 30 * 24 * time.Hour

// Marks are small per-session files under the client's state directory.
// Every write is best effort: a failed one never fails a hook.
type Marks struct {
	now      func() time.Time
	dir      string
	readOnly bool
}

// NewMarks keeps marks under configDir's grelot/state/marks folder.
func NewMarks(configDir string, now func() time.Time) *Marks {
	return &Marks{dir: filepath.Join(configDir, "grelot", "state", "marks"), now: now}
}

// ReadMarks reads the marks NewMarks keeps and never writes one: the
// marks of a client with no usable config, which leaves no state behind.
func ReadMarks(configDir string, now func() time.Time) *Marks {
	m := NewMarks(configDir, now)
	m.readOnly = true
	return m
}

// file names a mark by a hash, since a session key may hold any character.
func (m *Marks) file(kind, key string) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + key))
	return filepath.Join(m.dir, kind+"-"+hex.EncodeToString(sum[:16]))
}

// Has reports whether the mark is set.
func (m *Marks) Has(kind, key string) bool {
	_, ok := m.When(kind, key)
	return ok
}

// When is the time the mark was last set. A mark set over markLife ago is
// absent, whether or not a write has pruned it yet.
func (m *Marks) When(kind, key string) (time.Time, bool) {
	t, _, ok := m.read(kind, key)
	return t, ok
}

// Value is what the mark was set to, "" for one that is absent.
func (m *Marks) Value(kind, key string) string {
	_, value, _ := m.read(kind, key)
	return value
}

// maxMark is more than a mark holds.
const maxMark = 1024

func (m *Marks) read(kind, key string) (at time.Time, value string, ok bool) {
	data, err := statefile.Read(m.file(kind, key), maxMark)
	if err != nil || data == nil {
		return time.Time{}, "", false
	}
	when, value, _ := strings.Cut(string(data), "\n")
	at, err = time.Parse(time.RFC3339Nano, when)
	if err != nil || m.now().Sub(at) > markLife {
		return time.Time{}, "", false
	}
	return at, strings.TrimSuffix(value, "\n"), true
}

// Set sets the mark to now and drops the marks not set within markLife.
// ReadMarks' Set writes nothing.
func (m *Marks) Set(kind, key string) { m.SetTo(kind, key, "") }

// SetTo is Set for a mark that holds something.
func (m *Marks) SetTo(kind, key, value string) {
	if m.readOnly {
		return
	}
	file := m.file(kind, key)
	if was, err := statefile.Read(file, maxMark); err == nil { // when somebody else sets it just now, it is set
		_ = statefile.Replace(file, was, []byte(m.now().UTC().Format(time.RFC3339Nano)+"\n"+value+"\n"))
	}
	m.prune()
}

// First reports whether the mark is absent, and sets it.
func (m *Marks) First(kind, key string) bool {
	if m.Has(kind, key) {
		return false
	}
	m.Set(kind, key)
	return true
}

// Touch sets the mark unless it was set within every, so a caller that runs
// often writes about once per every, and a mark it keeps touching more
// often than markLife is never pruned.
func (m *Marks) Touch(kind, key string, every time.Duration) {
	if t, ok := m.When(kind, key); ok {
		if age := m.now().Sub(t); age >= 0 && age < every {
			return
		}
	}
	m.Set(kind, key)
}

// prune reads file ages on the wall clock, which file times are kept on,
// whatever clock the marks' own times come from.
func (m *Marks) prune() {
	now := time.Now()
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > markLife {
			_ = os.Remove(filepath.Join(m.dir, e.Name()))
		}
	}
}
