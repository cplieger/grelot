//go:build linux

package main

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/cplieger/go/core/envx"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/core/textsafe"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/grelot/internal/store"
)

var (
	keyData      = envx.K("DATA_DIR")
	keyHTTPS     = envx.K("LISTEN_ADDR")
	keyPlain     = envx.K("PLAIN_LISTEN_ADDR")
	keyOps       = envx.K("OPS_LISTEN_ADDR")
	keyKey       = envx.K("KEY_PATH")
	keyToken     = envx.K("GRELOT_TOKEN")
	keyLogFormat = envx.K("LOG_FORMAT")
	keyBuild     = envx.K("BUILD_VERSION") // an image can carry it
)

// config is what the server needs before anybody can reach it.
type config struct {
	key     masked.Secret // that every machine sends
	dir     string
	keyFile string // the server's own
	addrs   httpserver.PortAddrs
}

func opsAddr() string { return httpserver.ListenAddr(envx.String(keyOps), ":29251") }

// dataDir is the folder that holds the store and its backups. The commands need nothing else.
func dataDir() (string, error) {
	dir := cmp.Or(envx.String(keyData), "/data")
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("%s has to be a whole path, such as /data", keyData)
	}
	return dir, nil
}

// readConfig reads the environment. Its error names what to set, and never a value.
func readConfig() (config, error) {
	c := config{addrs: httpserver.PortAddrs{
		HTTPS: httpserver.ListenAddr(envx.String(keyHTTPS), ":29250"), Plain: httpserver.ListenAddr(envx.String(keyPlain), ":29252"), Ops: opsAddr(),
	}}
	var errs []error
	var err error
	if c.dir, err = dataDir(); err != nil {
		errs = append(errs, err)
	}
	if c.keyFile = cmp.Or(envx.String(keyKey), store.Config{Dir: c.dir}.KeyFile()); !filepath.IsAbs(c.keyFile) {
		errs = append(errs, fmt.Errorf("%s has to be a whole path, such as /data/keys/grelot.key", keyKey))
	}
	if c.key, err = envx.Secret(keyToken); err != nil {
		errs = append(errs, err)
	} else if !textsafe.IsToken68(c.key.Reveal()) {
		errs = append(errs, fmt.Errorf("%s holds a key that no program can send: take letters, digits and any of - . _ ~ + /", keyToken))
	}
	return c, errors.Join(errs...)
}
