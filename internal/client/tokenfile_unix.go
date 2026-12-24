//go:build !windows

package client

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// openNonblock makes the token file's open return at once on a FIFO, which
// the regular-file check then refuses; it does not change a regular
// file's reads.
const openNonblock = syscall.O_NONBLOCK

// checkMode refuses a config file that holds a token when another user can
// change it, by its mode or as its owner, and warns when everybody can read
// it. A group that can only read it is the user's choice.
func (c *Config) checkMode(file string, info fs.FileInfo) error {
	perm := info.Mode().Perm()
	if c.Token == "" || perm&0o077 == 0 {
		return nil
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if perm&0o022 != 0 || !ok || int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("client config %s holds the token and another user can change it (mode %o); make it yours and run chmod 600 %q", file, perm, file)
	}
	if perm&0o004 != 0 {
		c.warning = fmt.Sprintf("client config %s holds the token and everybody on this machine can read it; run chmod 600 %q", file, file)
	}
	return nil
}
