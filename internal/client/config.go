// Package client is the grelot command line's core: its config, the API
// client every verb and hook sends through, the provider a shell runs
// under, and the status line printed before every answer.
package client

import (
	"errors"
	"fmt"
	"io/fs"
	"net/textproto"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/cplieger/grelot/internal/canon"
	"github.com/cplieger/grelot/internal/safetext"
	"github.com/cplieger/grelot/internal/statefile"
	"github.com/cplieger/grelot/internal/yamlite"
)

// EnvTokenFile names a file holding the bearer token, which wins over the
// config file's token.
const EnvTokenFile = "GRELOT_TOKEN_FILE" //nolint:gosec // an environment variable name, not a credential

// maxConfigFile bounds the config file read.
const maxConfigFile = 64 << 10

// Config is the client config file, config.yaml under <user config
// dir>/grelot. Repos maps a normalized remote to the repo name its paths
// use; every key is normalized and every value one path component.
type Config struct {
	Repos    map[string]string `yaml:"repos"`
	Server   string            `yaml:"server"`
	Token    string            `yaml:"token"`
	Host     string            `yaml:"host"`
	Provider string            `yaml:"provider"`
}

// Dir is grelot's folder under the user config dir.
func Dir(configDir string) string { return filepath.Join(configDir, "grelot") }

// ConfigFile is the client config's path under the user config dir.
func ConfigFile(configDir string) string { return filepath.Join(Dir(configDir), "config.yaml") }

// loaded, when set, sees every config file LoadConfig reads; the tests
// compare each one's decoding with go-yaml's.
var loaded func(data []byte)

// LoadConfig reads the client config under configDir, takes the token from
// the file EnvTokenFile names when lookup finds it set, and defaults Host
// to hostname's answer. Every error is one line naming the file and the fix,
// and none names EnvTokenFile's value.
func LoadConfig(configDir string, lookup func(string) (string, bool), hostname func() (string, error)) (*Config, error) {
	cfg, file, err := readConfig(configDir)
	if err != nil {
		return nil, err
	}
	if err := cfg.finish(lookup, hostname); err != nil {
		return nil, fmt.Errorf("client config %s: %w; grelot help lists its keys", file, err)
	}
	return cfg, nil
}

// Settings is what the client config names that sends no token: the
// server, with no trailing slash, and its provider: setting.
type Settings struct {
	Server, Provider string
}

// LoadSettings reads only the client config's Settings, for grelot update
// and the hook-file notes, which send no token: a config whose token would
// not load still names them. It refuses the file on every rule LoadConfig
// reads it by, so update never runs on a config other commands refuse.
func LoadSettings(configDir string) (Settings, error) {
	cfg, file, err := readConfig(configDir)
	if err != nil {
		return Settings{}, err
	}
	server, err := checkServer(cfg.Server)
	if err != nil {
		return Settings{}, fmt.Errorf("client config %s: %w; grelot help lists its keys", file, err)
	}
	return Settings{Server: server, Provider: strings.TrimSpace(cfg.Provider)}, nil
}

// readConfig reads and decodes the client config file under configDir. It
// refuses an environment reference, which grelot never reads, and a file
// others can read that holds a token, by the open file's mode.
func readConfig(configDir string) (cfg *Config, file string, err error) {
	file = ConfigFile(configDir)
	data, info, err := statefile.ReadInfo(file, maxConfigFile)
	if err != nil {
		return nil, file, fmt.Errorf("grelot cannot read its client config %s: %w", file, err)
	}
	if info == nil {
		return nil, file, fmt.Errorf("grelot has no client config: write %s with server: <url> and token: <token>; run grelot help for the keys", file)
	}
	if loaded != nil {
		loaded(data)
	}
	cfg = &Config{}
	root, err := yamlite.Parse(data)
	if err == nil {
		err = root.Decode(cfg)
	}
	if err != nil {
		return nil, file, fmt.Errorf("client config %s: %w; grelot help lists its keys", file, err)
	}
	if unresolved := root.Refs(); len(unresolved) > 0 {
		return nil, file, fmt.Errorf("client config %s: environment references are not read: ${%s}; write the value, or the token's file in %s; grelot help lists the keys",
			file, strings.Join(unresolved, "}, ${"), EnvTokenFile)
	}
	if err := checkMode(info, cfg.Token != ""); err != nil {
		return nil, file, fmt.Errorf("client config %s %w; run chmod 600 %s", file, err, file)
	}
	return cfg, file, nil
}

func (c *Config) finish(lookup func(string) (string, bool), hostname func() (string, error)) error {
	server, err := checkServer(c.Server)
	if err != nil {
		return err
	}
	c.Server = server
	token, err := tokenFromFile(lookup)
	switch {
	case err == nil:
		// net/http refuses to send a value a header cannot carry, as a
		// transport error naming no channel, so load refuses it here instead.
		if !safetext.HeaderValue(token) {
			return fmt.Errorf("%s names a file holding a character a header value cannot carry, such as a second line ending; write the token on one line", EnvTokenFile)
		}
		// A header drops the token's trailing spaces and tabs, and the server
		// refuses a padded token, so the token kept, and every redaction
		// needle, is the trimmed form.
		c.Token = textproto.TrimString(token)
	case errors.Is(err, errNoTokenFile):
		if c.Token, err = configToken(c.Token); err != nil {
			return err
		}
	default:
		// The message ends with its fix for the file; the config file's
		// token is the other way out, offered only when it would load.
		if tok, terr := configToken(c.Token); terr == nil && tok != "" {
			return fmt.Errorf("%w, or unset %s to use the config file's token", err, EnvTokenFile)
		}
		return err
	}
	if c.Token == "" {
		return fmt.Errorf("token is missing: set token: <token>, or %s to a file holding it", EnvTokenFile)
	}
	if c.Host = strings.TrimSpace(c.Host); c.Host == "" {
		if h, err := hostname(); err == nil {
			c.Host = h
		}
	}
	c.Provider = strings.TrimSpace(c.Provider)
	return c.normalizeRepos()
}

// configToken returns the config file's token as a header carries it. It
// first trims leading and trailing ASCII whitespace (spaces, tabs, CR and
// LF), then refuses a token that still holds a character a header value
// cannot carry. An empty result is no token.
func configToken(raw string) (string, error) {
	token := textproto.TrimString(raw)
	if !safetext.HeaderValue(token) {
		return "", errors.New("token holds a character a header value cannot carry; write the token on one line")
	}
	return token, nil
}

// checkServer answers the server URL with no trailing slash: http or https,
// a host, and no user, query or fragment.
func checkServer(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("server is missing: set server: <url of the grelot server>")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != schemeHTTP && u.Scheme != schemeHTTPS) || u.Host == "" ||
		u.User != nil || strings.ContainsAny(raw, "?#") || u.Opaque != "" {
		// The raw URL is never quoted: its user or query can hold a credential.
		return "", errors.New("server is not an http or https URL with a host and no user, query or fragment: set server: https://<host>[:<port>]")
	}
	if strings.ContainsFunc(u.Host, func(r rune) bool { return r >= utf8.RuneSelf }) {
		// NO_PROXY matches ASCII names alone, so a host written otherwise
		// could reach a proxy it names.
		return "", errors.New("server's host is not ASCII: write it in its ASCII (xn--) form")
	}
	return strings.TrimRight(raw, "/"), nil
}

// normalizeRepos keys the alias map by normalized remote, since every
// lookup normalizes first, and refuses a value that is not one path
// component, since it becomes one in every canonical path.
func (c *Config) normalizeRepos() error {
	if len(c.Repos) == 0 {
		return nil
	}
	out := make(map[string]string, len(c.Repos))
	for remote, name := range c.Repos {
		norm, ok := canon.NormalizeRemote(remote)
		if !ok && !strings.Contains(remote, "://") {
			// The normalized form, host/owner/name, carries no scheme.
			norm, ok = canon.NormalizeRemote("https://" + remote)
		}
		// No refusal quotes the remote, raw or normalized: its user can hold
		// a credential, which git's scp form keeps in the normalized path.
		if !ok {
			return fmt.Errorf("repos: the remote named %q is not a git remote with a host, such as github.com/<owner>/<repo>", name)
		}
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			return fmt.Errorf("repos: the remote named %q: the name must be one path component, the repo name", name)
		}
		if prev, dup := out[norm]; dup && prev != name {
			return fmt.Errorf("repos: the remotes named %q and %q are two spellings of one remote", prev, name)
		}
		out[norm] = name
	}
	c.Repos = out
	return nil
}

// checkMode refuses a config file others can read when it holds a token.
// Go ignores the mode bits on Windows, where the user's AppData ACL guards
// the file (https://pkg.go.dev/os#Chmod).
func checkMode(info fs.FileInfo, holdsToken bool) error {
	if runtime.GOOS == "windows" || !holdsToken || info.Mode().Perm()&0o077 == 0 {
		return nil
	}
	return fmt.Errorf("holds the token and is mode %o, readable by others", info.Mode().Perm())
}
