// Package statefile keeps the client's small state files, each replaced
// whole so a reader never sees half of one.
package statefile

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	"github.com/cplieger/go/filesafe"
)

// Replace writes data to file atomically, creating missing directories. Off
// Windows the file is mode 0600 and new directories 0700; on Windows they
// inherit the directory's ACL. It is not cancellable: callers write it best
// effort inside an answer they have already received.
func Replace(file string, data []byte) error {
	var opts []filesafe.WriteOption
	if runtime.GOOS == "windows" {
		// filesafe's mode options return ErrModeUnsupported on Windows,
		// where Go's chmod only sets the read-only attribute.
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return err
		}
	} else {
		opts = []filesafe.WriteOption{filesafe.WithMode(0o600), filesafe.WithMkdirMode(0o700)}
	}
	_, err := filesafe.WriteFile(context.Background(), file, data, opts...)
	return err
}

// Read returns the content of file, an absolute path, and nil with no error
// when it does not exist. A file over limit bytes, or one that is not a
// regular file, is an error; a FIFO is refused without blocking.
func Read(file string, limit int64) ([]byte, error) {
	data, err := filesafe.ReadBounded(context.Background(), file, limit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return data, err
}
