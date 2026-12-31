package client

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"
)

// errNotHome is the end of a connection that would have carried the key in clear out of the home network.
var errNotHome = errors.New("the address is not at home")

// keepAtHome has a transport that goes to a server without encryption connect to addresses at home alone, and through no proxy: the
// key can be read on the way. It looks at the address that the name has led to, in the moment of the connection, so nothing has gone
// out when it refuses.
func keepAtHome(t *http.Transport, server string) {
	if !strings.HasPrefix(server, schemeHTTP+"://") {
		return
	}
	t.Proxy = nil
	t.DialContext = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		if at, err := netip.ParseAddrPort(address); err != nil || !home(at.Addr()) {
			return errNotHome
		}
		return nil
	}}).DialContext
}

// home says that an address is of this machine or of a private network. The server takes a key without encryption from the same ones.
func home(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate()
}
