//go:build !windows

package statefile

import (
	"os"
	"syscall"
)

// openRead opens file for reading without blocking on a FIFO, which the
// regular-file check then refuses.
func openRead(file string) (*os.File, error) {
	return os.OpenFile(file, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

func rename(root *os.Root, from, to string, same func() error) error {
	if err := same(); err != nil {
		return err
	}
	return root.Rename(from, to)
}
