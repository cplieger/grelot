// Package client is what every command and hook of grelot stands on: its config, the calls to
// the server, and the provider a shell runs under.
package client

import (
	"errors"
	"fmt"
	"io/fs"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/cplieger/grelot/internal/canon"
	"github.com/cplieger/grelot/internal/jsonfile"
	"github.com/cplieger/grelot/internal/safetext"
	"github.com/cplieger/grelot/internal/statefile"
)

// EnvKeyFile names a file holding the bearer key, which wins over the
// config file's key.
const EnvKeyFile = "GRELOT_KEY_FILE" //nolint:gosec // an environment variable name, not a credential

// maxConfigFile bounds the config file read.
const maxConfigFile = 64 << 10

// Config is the client config file, config.json under <user config
// dir>/grelot. Repos maps a normalized remote to the repo name its paths
// use; every key is normalized and every value one path component.
type Config struct {
	Repos    map[string]string `json:"repos"`
	Server   string            `json:"server"`
	Key      string            `json:"key"`
	Provider string            `json:"provider"`
	warning  string
}

// Warning says that everybody can read the config file's key, and the
// fix, or "".
func (c *Config) Warning() string { return c.warning }

// Dir is grelot's folder under the user config dir.
func Dir(configDir string) string { return filepath.Join(configDir, "grelot") }

// ConfigFile is the client config's path under the user config dir.
func ConfigFile(configDir string) string { return filepath.Join(Dir(configDir), "config.json") }

// askKey is how a machine gets its key.
const askKey = "each machine has a key of its own, so ask the user to make one for this machine"

// form is what a config file holds at the least.
const form = `{"server": "https://<host>", "key": "<key>"}`

// LoadConfig reads the client config under configDir, and takes the key from
// the file EnvKeyFile names when lookup finds it set. Every error is one line naming the file and the fix,
// and none names EnvKeyFile's value.
func LoadConfig(configDir string, lookup func(string) (string, bool)) (*Config, error) {
	cfg, err := LoadSettings(configDir)
	if err != nil {
		return nil, err
	}
	if err = cfg.finish(lookup); err != nil {
		return nil, fmt.Errorf("client config %s: %w", ConfigFile(configDir), err)
	}
	return cfg, nil
}

// LoadSettings reads the server and the provider that the config names, for what needs no key.
func LoadSettings(configDir string) (*Config, error) {
	file := ConfigFile(configDir)
	cfg, err := readConfig(file)
	if err == nil {
		cfg.Server, err = checkServer(cfg.Server)
	}
	if err != nil {
		return nil, fmt.Errorf("client config %s: %w", file, err)
	}
	cfg.Provider = strings.TrimSpace(cfg.Provider)
	return cfg, nil
}

var envRE = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`)

// readConfig reads and decodes the client config file. It refuses an environment reference,
// which grelot never reads, and a file others can change that holds a key, by the open
// file's mode.
func readConfig(file string) (*Config, error) {
	data, info, err := statefile.ReadInfo(file, maxConfigFile)
	if err != nil {
		return nil, fmt.Errorf("it cannot be read: %w", err)
	}
	if info == nil {
		if _, err := os.Stat(strings.TrimSuffix(file, "json") + "yaml"); err == nil {
			return nil, errors.New("it is not there, and config.yaml is of version 1, whose token opens nothing any more: " + askKey + ". Then write " + form + ` into it, with "provider" and "repos" where you had them, and delete config.yaml`)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("it is not there: %w", err)
		}
		return nil, errors.New("it is not there: " + askKey + ", and write " + form + " into it")
	}
	data = jsonfile.Text(data)
	cfg := &Config{}
	if err := jsonfile.Decode(data, cfg); err != nil {
		return nil, fmt.Errorf("%w; it holds server and key, and where you want them provider and repos", err)
	}
	if ref := envRE.Find(data); ref != nil {
		return nil, fmt.Errorf("environment references are not read: %s; write the value, or the key's file in %s", ref, EnvKeyFile)
	}
	if err := cfg.checkMode(file, info); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) finish(lookup func(string) (string, bool)) error {
	if err := c.key(lookup); err != nil {
		return err
	}
	return c.normalizeRepos()
}

// key finds the key, in its own file or in the settings.
func (c *Config) key(lookup func(string) (string, bool)) error {
	key, err := keyFromFile(lookup)
	switch {
	case err == nil:
		// net/http refuses to send a value a header cannot carry, as a
		// transport error naming no channel, so load refuses it here instead.
		if !safetext.HeaderValue(key) {
			return fmt.Errorf("%s names a file holding a character a header value cannot carry, such as a second line ending; write the key on one line", EnvKeyFile)
		}
		// A header drops the key's trailing spaces and tabs, and the server
		// refuses a padded key, so the key kept, and every redaction
		// needle, is the trimmed form.
		c.Key = textproto.TrimString(key)
	case errors.Is(err, errNoKeyFile):
		if c.Key, err = configKey(c.Key); err != nil {
			return err
		}
	default:
		// The message ends with its fix for the file; the config file's
		// key is the other way out, offered only when it would load.
		if tok, terr := configKey(c.Key); terr == nil && tok != "" {
			return fmt.Errorf("%w, or unset %s to use the config file's key", err, EnvKeyFile)
		}
		return err
	}
	if c.Key == "" {
		return fmt.Errorf(`key is missing: %s. Then add "key": "<key>", or set %s to a file holding it`, askKey, EnvKeyFile)
	}
	return nil
}

// configKey returns the config file's key as a header carries it. It
// first trims leading and trailing ASCII whitespace (spaces, tabs, CR and
// LF), then refuses a key that still holds a character a header value
// cannot carry. An empty result is no key.
func configKey(raw string) (string, error) {
	key := textproto.TrimString(raw)
	if !safetext.HeaderValue(key) {
		return "", errors.New("key holds a character a header value cannot carry; write the key on one line")
	}
	return key, nil
}

// checkServer answers the server URL with no trailing slash: http or https,
// a host, and no user, query or fragment.
func checkServer(raw string) (string, error) {
	if raw == "" {
		return "", errors.New(`server is missing: add "server": "https://<host>"`)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != schemeHTTP && u.Scheme != schemeHTTPS) || u.Host == "" ||
		u.User != nil || strings.ContainsAny(raw, "?#") || u.Opaque != "" {
		// The raw URL is never quoted: its user or query can hold a credential.
		return "", errors.New("server is not an http or https URL with a host and no user, query or fragment: write https://<host>[:<port>]")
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
