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
)

var (
	keyData      = envx.K("DATA_DIR")
	keyPlain     = envx.K("PLAIN_LISTEN_ADDR")
	keyOps       = envx.K("OPS_LISTEN_ADDR")
	keyToken     = envx.K("GRELOT_TOKEN")
	keyLogFormat = envx.K("LOG_FORMAT")
)

// config is what the server needs before anybody can reach it.
type config struct {
	key   masked.Secret // that every machine sends
	dir   string
	plain string
	ops   string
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
	c := config{
		plain: httpserver.ListenAddr(envx.String(keyPlain), ":29252"), ops: opsAddr(),
	}
	var errs []error
	var err error
	if c.dir, err = dataDir(); err != nil {
		errs = append(errs, err)
	}
	if c.key, err = envx.Secret(keyToken); err != nil {
		errs = append(errs, err)
	} else if !textsafe.IsToken68(c.key.Reveal()) {
		errs = append(errs, fmt.Errorf("%s holds a key that no program can send: take letters, digits and any of - . _ ~ + /", keyToken))
	}
	errs = append(errs, httpserver.CheckListenAddrs(
		httpserver.ListenSetting{Name: keyPlain.String(), Addr: c.plain}, httpserver.ListenSetting{Name: keyOps.String(), Addr: c.ops},
	))
	return c, errors.Join(errs...)
}
