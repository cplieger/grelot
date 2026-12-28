// Package statefile keeps the client's small state files, each replaced
// whole so a reader never sees half of one. It uses only the standard
// library; its rules are go/filesafe's as the client used them.
package statefile

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// errTooLarge is a file over the limit Read was given.
var errTooLarge = errors.New("statefile: file exceeds its size limit")

// errNotRegular is a target or a read that is not a regular file.
var errNotRegular = errors.New("not a regular file")

// ErrChanged is a file that is no longer what the caller has seen there.
var ErrChanged = errors.New("somebody has changed it meanwhile")

// afterOpen runs once Replace holds its folder open; tests swap the folder
// there.
var afterOpen = func(string) {}

// Replace writes data to file atomically, creating missing directories, where
// the file still holds what the caller has seen: was, or nil for a file that
// was not there. It looks right before the new file takes the place, each
// time it tries, and else leaves all as it is with ErrChanged. Off
// Windows the file is mode 0600 and new directories 0700; on Windows they
// inherit the directory's ACL. A link or anything but a regular file at
// file is refused, never replaced. Every step after the folder is opened
// goes through that open folder, so a folder swapped for a link meanwhile
// cannot move the write. It is not cancellable: callers write it best
// effort inside an answer they have already received.
func Replace(file string, was, data []byte) (err error) {
	dir, name := filepath.Split(file)
	if dir == "" {
		dir = "."
	}
	root, err := openFolder(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	afterOpen(dir)
	same := func() error { return unchanged(root, name, was) }
	if err := same(); err != nil {
		return err
	}
	tmp, f, err := createTemp(root, name)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = root.Remove(tmp)
		}
	}()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if renameErr := rename(root, tmp, name, same); renameErr != nil {
		return renameErr
	}
	return syncDir(root)
}

// unchanged checks that name is a regular file that holds was, or that there
// is none when was is nil.
func unchanged(root *os.Root, name string, was []byte) error {
	info, err := root.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist) && was == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return ErrChanged
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		return fmt.Errorf("statefile: the target is %w (%s), so it is not replaced", errNotRegular, info.Mode().Type())
	case was == nil:
		return ErrChanged
	}
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	now, err := io.ReadAll(io.LimitReader(f, int64(len(was))+1))
	if err == nil && !bytes.Equal(now, was) {
		err = ErrChanged
	}
	return err
}

// openFolder opens dir, creating its missing folders (0700 off Windows)
// through the nearest folder that exists, so a folder swapped for a link
// while they are made cannot move them, or the write, elsewhere.
func openFolder(dir string) (*os.Root, error) {
	dir = filepath.Clean(dir)
	root, err := os.OpenRoot(dir)
	if !errors.Is(err, fs.ErrNotExist) {
		return root, err
	}
	ancestor, rel, err := nearestFolder(dir)
	if err != nil {
		return nil, err
	}
	defer ancestor.Close()
	if mkErr := ancestor.MkdirAll(rel, 0o700); mkErr != nil {
		return nil, mkErr
	}
	sub, err := ancestor.OpenRoot(rel)
	if err != nil {
		return nil, err
	}
	if madeErr := madeFolder(ancestor, rel, sub); madeErr != nil {
		_ = sub.Close()
		return nil, madeErr
	}
	return sub, nil
}

// madeFolder checks that the folder opened as sub is the one made at rel
// under ancestor: every level of rel a folder and no link, and the last
// one the folder opened, so a level swapped for a link after it was made
// is refused.
func madeFolder(ancestor *os.Root, rel string, sub *os.Root) error {
	var last fs.FileInfo
	for prefix := ""; ; {
		head, rest, more := strings.Cut(rel, string(filepath.Separator))
		prefix = filepath.Join(prefix, head)
		info, err := ancestor.Lstat(prefix)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errors.New("statefile: a folder it made was replaced, so nothing is written")
		}
		last = info
		if !more {
			break
		}
		rel = rest
	}
	opened, err := sub.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(last, opened) {
		return errors.New("statefile: a folder it made was replaced, so nothing is written")
	}
	return nil
}

// nearestFolder opens the nearest folder above dir that exists, and
// answers dir's path below it.
func nearestFolder(dir string) (*os.Root, string, error) {
	missing := []string{filepath.Base(dir)}
	for base := filepath.Dir(dir); ; base = filepath.Dir(base) {
		ancestor, err := os.OpenRoot(base)
		switch {
		case err == nil:
			return ancestor, filepath.Join(missing...), nil
		case !errors.Is(err, fs.ErrNotExist) || filepath.Dir(base) == base:
			return nil, "", err
		}
		missing = append([]string{filepath.Base(base)}, missing...)
	}
}

// createTemp creates .<name>.<random>.tmp beside name, mode 0600, failing
// rather than opening one that exists.
func createTemp(root *os.Root, name string) (string, *os.File, error) {
	for range 10 {
		b := make([]byte, 8)
		_, _ = rand.Read(b) // crypto/rand.Read never returns an error.
		tmp := "." + name + "." + hex.EncodeToString(b) + ".tmp"
		f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return tmp, f, err
	}
	return "", nil, errors.New("statefile: no free temporary name")
}

// syncDir makes the rename durable off Windows, where a folder can be
// opened and synced.
func syncDir(root *os.Root) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

// Read returns the content of file, and nil with no error when it does not
// exist. A link is followed. A file over limit bytes is an error, and
// one that is not a regular file an error; a FIFO is refused without
// blocking.
func Read(file string, limit int64) ([]byte, error) {
	data, _, err := ReadInfo(file, limit)
	return data, err
}

// ReadInfo is Read that also answers the file information of the file it
// read, from the open file itself; both are nil for a missing file.
func ReadInfo(file string, limit int64) (data []byte, info fs.FileInfo, err error) {
	f, err := openRead(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			data, info, err = nil, nil, cerr
		}
	}()
	info, err = f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("statefile: %w (%s)", errNotRegular, info.Mode().Type())
	}
	data, err = io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(data)) > limit {
		return nil, nil, fmt.Errorf("%w of %d bytes", errTooLarge, limit)
	}
	return data, info, nil
}
