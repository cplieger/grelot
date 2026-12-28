package client

import (
	"github.com/cplieger/grelot/internal/provider"
)

// Shell is what provider detection reads of the shell a command runs in.
type Shell struct {
	// Lookup reads an environment variable.
	Lookup func(name string) (string, bool)
	// Ancestors are the client's ancestor process names, nearest first.
	Ancestors []string
}

// Choose picks the provider a command runs under: flag (--provider), then
// configured, the client config's provider, then detection. Its errors
// are the provider package's one-line refusals, printed as they are.
func Choose(set *provider.Set, flag, configured string, sh Shell) (*provider.Provider, error) {
	override := flag
	if override == "" {
		override = configured
	}
	return set.Detect(override, sh.Lookup, sh.Ancestors)
}

// Session is the Grelot-Session value for p in this shell. A provider with
// no session variable, or a shell that does not set it, answers a
// *provider.NoSessionError and never an empty session.
func Session(p *provider.Provider, lookup func(string) (string, bool)) (string, error) {
	id, err := p.SessionID(lookup)
	if err != nil {
		return "", err
	}
	return p.Name + ":" + id, nil
}
