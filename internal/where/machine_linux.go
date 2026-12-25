package where

import (
	"context"
	"io"
	"io/fs"
	"os"
)

// Machine is this machine's value for where.machine, or "" when no source
// names one.
func Machine(context.Context) string { return linuxMachine(os.DirFS("/")) }

// linuxMachine reads the sources in order over sys, the filesystem root. A
// container's /etc/machine-id names its image, not the machine, so it is read
// only outside one.
func linuxMachine(sys fs.FS) string {
	if raw, err := readSmall(sys, "sys/class/dmi/id/product_uuid"); err == nil {
		if v := machineValue(kindDMI, raw); v != "" {
			return v
		}
	}
	if inContainer(sys) {
		return ""
	}
	if raw, err := readSmall(sys, "etc/machine-id"); err == nil {
		return machineValue(kindMachineID, raw)
	}
	return ""
}

func inContainer(sys fs.FS) bool {
	for _, marker := range []string{".dockerenv", "run/.containerenv"} {
		if _, err := fs.Stat(sys, marker); err == nil {
			return true
		}
	}
	return false
}

// readSmall reads at most 256 bytes of name, enough for every id source.
func readSmall(fsys fs.FS, name string) (string, error) {
	f, err := fsys.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 256))
	return string(b), err
}
