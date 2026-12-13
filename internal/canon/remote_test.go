package canon

import (
	"testing"

	"github.com/cplieger/grelot/v2/internal/where"
)

func TestRemoteKey_spellingsShareOneHash(t *testing.T) {
	// printf '%s' github.com/cplieger/toolbelt | openssl dgst -sha256 -hmac 'grelot remote', cut to 32 hex.
	const want = "3b9c6e0d9248a2015132854ae815633b" // gitleaks:allow
	for _, raw := range []string{
		"git@github.com:cplieger/toolbelt.git",
		"https://github.com/cplieger/toolbelt.git",
		"https://github.com/cplieger/toolbelt",
		"https://GITHUB.com/cplieger/toolbelt.git",
		"ssh://git@github.com/cplieger/toolbelt",
	} {
		norm, _ := remoteKey(raw)
		if got := where.Remote(norm); got != want {
			t.Errorf("%q: hash %q, want %q", raw, got, want)
		}
	}
}

// A repos: key may be written as host/owner/name, with no scheme.
func TestRemoteKey_takesAKeyWithNoScheme(t *testing.T) {
	for raw, want := range map[string]string{
		"gitlab.example.com/team/docs":          "gitlab.example.com/team/docs",
		"git@gitlab.example.com:team/docs.git":  "gitlab.example.com/team/docs",
		"https://GitLab.example.com/team/docs/": "gitlab.example.com/team/docs",
	} {
		if got, ok := RemoteKey(raw); !ok || got != want {
			t.Errorf("RemoteKey(%q) = %q, %v; want %q", raw, got, ok, want)
		}
	}
	for _, raw := range []string{"/srv/git/docs", "https://me:pw@/o/docs"} {
		if got, ok := RemoteKey(raw); ok {
			t.Errorf("RemoteKey(%q) keyed %q, want refused", raw, got)
		}
	}
}

// A host outside ASCII names no repository, so a homograph of a forge's
// host never takes that forge's repositories: its clone is local.
func TestRemoteKey_refusesAHomographHost(t *testing.T) {
	for _, raw := range []string{
		"git@g\u0130thub.com:cplieger/toolbelt.git",
		"https://g\u0130thub.com/cplieger/toolbelt",
		"https://g%C4%B0thub.com/cplieger/toolbelt",
		"https://gitlab.co\u212a.example/o/r",
	} {
		if got, ok := remoteKey(raw); ok {
			t.Errorf("remoteKey(%q) keyed %q, want refused", raw, got)
		}
		if got, ok := RemoteKey(raw); ok {
			t.Errorf("RemoteKey(%q) keyed %q, want refused", raw, got)
		}
	}
}

func TestRepoName(t *testing.T) {
	repos := map[string]string{"gitlab.example.com/team/docs": "team-docs"}
	if got := repoName("github.com/cplieger/docs", repos); got != "docs" {
		t.Errorf("no alias: got %q, want docs", got)
	}
	if got := repoName("gitlab.example.com/team/docs", repos); got != "team-docs" {
		t.Errorf("alias: got %q, want team-docs", got)
	}
}
