//go:build !windows

package client

import "syscall"

// openNonblock makes the token file's open return at once on a FIFO, which
// the regular-file check then refuses; it does not change a regular
// file's reads.
const openNonblock = syscall.O_NONBLOCK
