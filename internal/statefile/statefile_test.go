package statefile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReplace_createsDirectoryAndReplacesWhole(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a", "b", "state")
	if err := Replace(file, nil, []byte("first, longer content")); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if err := Replace(file, []byte("first, longer content"), []byte("second")); err != nil {
		t.Fatalf("Replace again: %v", err)
	}
	got, err := os.ReadFile(file)
	if err != nil || string(got) != "second" {
		t.Fatalf("content = %q, %v; want %q", got, err, "second")
	}
	entries, err := os.ReadDir(filepath.Dir(file))
	if err != nil || len(entries) != 1 {
		t.Errorf("directory holds %d entries (%v), want only the state file", len(entries), err)
	}
}

// "It compares before every try of the rename. Not the same any more: it leaves the file and says so."
func TestReplace_changedMeanwhile(t *testing.T) {
	for name, c := range map[string]struct {
		was  []byte // what the caller has seen
		now  string // what lies there when it writes, "" for nothing
		late string // what is written there once it has begun
	}{
		"before it begins":                   {[]byte("seen"), "edited", ""},
		"by as many letters":                 {[]byte("seen"), "SEEN", ""},
		"by one more":                        {[]byte("seen"), "seen.", ""},
		"after it has begun":                 {[]byte("seen"), "seen", "edited"},
		"there was none":                     {nil, "new", ""},
		"there was none, until it has begun": {nil, "", "new"},
		"it is gone":                         {[]byte("seen"), "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "state")
			put := func(text string) {
				if text == "" {
					return
				}
				if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			put(c.now)
			afterOpen = func(string) { put(c.late) }
			t.Cleanup(func() { afterOpen = func(string) {} })
			if err := Replace(file, c.was, []byte("ours")); !errors.Is(err, ErrChanged) {
				t.Errorf("Replace: %v, want that somebody has changed it", err)
			}
			want := c.now
			if c.late != "" {
				want = c.late
			}
			if got, _ := os.ReadFile(file); string(got) != want {
				t.Errorf("it holds %q, want %q", got, want)
			}
			if all, _ := os.ReadDir(filepath.Dir(file)); len(all) > 1 {
				t.Errorf("%d files are left", len(all))
			}
		})
	}
}

func TestReplace_unwritableDirectoryFails(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Replace(filepath.Join(blocker, "state"), nil, []byte("x")); err == nil {
		t.Error("Replace under a regular file succeeded, want an error")
	}
}

func TestReplace_failedRenameLeavesNoTemporaryFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "state")
	if err := os.MkdirAll(filepath.Join(target, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Replace(target, nil, []byte("x")); err == nil {
		t.Fatal("Replace over a non-empty directory succeeded, want an error")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Errorf("directory holds %d entries (%v), want only the blocking directory", len(entries), err)
	}
}

func TestRead(t *testing.T) {
	dir := t.TempDir()
	t.Run("missing", func(t *testing.T) {
		got, err := Read(filepath.Join(dir, "none"), 10)
		if got != nil || err != nil {
			t.Errorf("Read(missing) = %q, %v; want nil, nil", got, err)
		}
	})
	t.Run("at the limit", func(t *testing.T) {
		file := filepath.Join(dir, "four")
		if err := os.WriteFile(file, []byte("0123"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := Read(file, 4)
		if string(got) != "0123" || err != nil {
			t.Errorf("Read(cap 4) = %q, %v; want %q", got, err, "0123")
		}
	})
	t.Run("past the limit is refused, not cut", func(t *testing.T) {
		file := filepath.Join(dir, "long")
		if err := os.WriteFile(file, []byte("0123456789"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := Read(file, 4); got != nil || !errors.Is(err, errTooLarge) {
			t.Errorf("Read(cap 4) = %q, %v; want nil and errTooLarge", got, err)
		}
	})
	t.Run("directory", func(t *testing.T) {
		if _, err := Read(dir, 10); err == nil {
			t.Error("Read(directory) succeeded, want an error")
		}
	})
}
