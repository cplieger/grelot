// Package statefile keeps the client's small state files, each replaced
// whole so a reader never sees half of one. It uses only the standard
// library; its rules are go/filesafe's as the client used them.
package statefile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// ErrTooLarge is a file over the limit Read was given.
var ErrTooLarge = errors.New("statefile: file exceeds its size limit")

// errNotRegular is a target or a read that is not a regular file.
var errNotRegular = errors.New("not a regular file")

// afterOpen runs once Replace holds its folder open; tests swap the folder
// there.
var afterOpen = func(string) {}

// Replace writes data to file atomically, creating missing directories. Off
// Windows the file is mode 0600 and new directories 0700; on Windows they
// inherit the directory's ACL. A link or anything but a regular file at
// file is refused, never replaced. Every step after the folder is opened
// goes through that open folder, so a folder swapped for a link meanwhile
// cannot move the write. It is not cancellable: callers write it best
// effort inside an answer they have already received.
func Replace(file string, data []byte) (err error) {
	dir, name := filepath.Split(file)
	if dir == "" {
		dir = "."
	}
	if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
		return mkErr
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	afterOpen(dir)
	switch info, statErr := root.Lstat(name); {
	case errors.Is(statErr, fs.ErrNotExist):
	case statErr != nil:
		return statErr
	case !info.Mode().IsRegular():
		return fmt.Errorf("statefile: the target is %w (%s), so it is not replaced", errNotRegular, info.Mode().Type())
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
	if renameErr := rename(root, tmp, name); renameErr != nil {
		return renameErr
	}
	return syncDir(root)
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
// exist. A link is followed. A file over limit bytes is ErrTooLarge, and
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
		return nil, nil, fmt.Errorf("%w of %d bytes", ErrTooLarge, limit)
	}
	return data, info, nil
}
