//go:build !windows

package client

import "syscall"

// The errnos of a refused or reset connection, and of a timeout the
// network reports itself.
var (
	refusedErrnos = []syscall.Errno{syscall.ECONNREFUSED}
	resetErrnos   = []syscall.Errno{syscall.ECONNRESET, syscall.EPIPE, syscall.ECONNABORTED}
	timeoutErrnos = []syscall.Errno{syscall.ETIMEDOUT}
)
