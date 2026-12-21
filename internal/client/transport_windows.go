package client

import "syscall"

// The Winsock errnos of a refused or reset connection, and of a timeout
// the network reports itself.
var (
	refusedErrnos = []syscall.Errno{syscall.ECONNREFUSED, 10061}                                                              // WSAECONNREFUSED
	resetErrnos   = []syscall.Errno{syscall.ECONNRESET, syscall.EPIPE, syscall.WSAECONNRESET, syscall.WSAECONNABORTED, 10052} // WSAENETRESET
	timeoutErrnos = []syscall.Errno{10060}                                                                                    // WSAETIMEDOUT
)
