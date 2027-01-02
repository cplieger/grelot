package statefile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// renameRetry bounds the retries of a rename another process's open handle
// refuses.
const renameRetry = time.Second

// openRead opens file sharing read, write and delete access, so a reader
// never stops a Replace from renaming over the file.
func openRead(file string) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(longPath(file))
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: file, Err: err}
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil,
		syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL|syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: file, Err: err}
	}
	return os.NewFile(uintptr(h), file), nil
}

// longPath gives an absolute path of MAX_PATH or more the \\?\ prefix,
// which CreateFile needs to open it where long paths are not turned on, as
// package os does for its own calls.
func longPath(p string) string {
	const maxPath = 248
	if len(p) < maxPath || !filepath.IsAbs(p) || strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) {
		return p
	}
	p = filepath.Clean(p)
	if strings.HasPrefix(p, `\\`) {
		return `\\?\UNC\` + p[2:]
	}
	return `\\?\` + p
}

// rename retries, for up to renameRetry, a rename another process's handle
// refuses: an antivirus scan or an indexer can hold the file a moment, and an
// editor that saves it.
func rename(root *os.Root, from, to string, same func() error) error {
	deadline := time.Now().Add(renameRetry)
	for {
		err := same()
		if err == nil {
			err = root.Rename(from, to)
		}
		if err == nil || !transientRename(err) || time.Now().After(deadline) {
			return err
		}
		<-time.NewTimer(20 * time.Millisecond).C
	}
}

func transientRename(err error) bool {
	const errorSharingViolation syscall.Errno = 32
	return errors.Is(err, syscall.ERROR_ACCESS_DENIED) || errors.Is(err, errorSharingViolation)
}
