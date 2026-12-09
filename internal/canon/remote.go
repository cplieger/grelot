package canon

import (
	"path"
	"strings"

	"github.com/cplieger/forgeapi/v3"
)

// remoteKey is the canonical name of the repository a git remote names,
// forgeapi's Remote.Key; false for a remote it cannot name, such as a
// local path.
func remoteKey(raw string) (string, bool) {
	r, ok := forgeapi.ParseRemote(raw)
	if !ok {
		return "", false
	}
	return r.Key(), true
}

// RemoteKey is remoteKey for the client config's repos: keys, which may be
// written with no scheme, as host/owner/name; one with a scheme is read
// only as written.
func RemoteKey(raw string) (string, bool) {
	if k, ok := remoteKey(raw); ok || strings.Contains(raw, "://") {
		return k, ok
	}
	return remoteKey("https://" + raw)
}

// repoName is the <repo> of a remote key: its alias in repos, or its last
// component.
func repoName(key string, repos map[string]string) string {
	if r, ok := repos[key]; ok {
		return r
	}
	return path.Base(key)
}
