package client

import "io/fs"

// openNonblock is no flag on Windows, which has no FIFO a path opens.
const openNonblock = 0

// checkMode judges nothing: Go ignores the mode bits on Windows, where the
// user's AppData ACL guards the file (https://pkg.go.dev/os#Chmod).
func (*Config) checkMode(string, fs.FileInfo) error { return nil }
