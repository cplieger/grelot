package client

import (
	"encoding/json"
	"path/filepath"

	"github.com/cplieger/grelot/v2/internal/statefile"
)

// Facts is what the client keeps from the server's last answer that named
// it: the server's version, which the status line compares with the
// client's. AckRefused is
// the client version whose inbox ack that server refused as too old, so the
// watcher and the stop hold stop waking for messages it cannot mark read.
type Facts struct {
	Version    string `json:"version,omitempty"`
	AckRefused string `json:"ack_refused,omitempty"`
}

// CannotAck is the upgrade line when the cached facts say this client of
// version client cannot ack on the server, "" otherwise. A newer client,
// or a server no longer newer, clears it.
func CannotAck(configDir, client string) string {
	f := LoadFacts(configDir)
	if f.AckRefused != client || !older(client, f.Version) {
		return ""
	}
	return upgradeLine(client, f.Version)
}

// NoteAck records whether the server refused this client's ack as too old.
func NoteAck(configDir, client string, refused bool) {
	f := LoadFacts(configDir)
	f.AckRefused = ""
	if refused {
		f.AckRefused = client
	}
	saveFacts(configDir, f)
}

// maxFactsFile bounds the facts file read.
const maxFactsFile = 4 << 10

// stateDir is the folder of the client's own state files.
func stateDir(configDir string) string { return filepath.Join(Dir(configDir), "state") }

func factsFile(configDir string) string { return filepath.Join(stateDir(configDir), "server.json") }

// LoadFacts reads the cached facts; a missing, unreadable or malformed file
// gives none.
func LoadFacts(configDir string) Facts {
	data, err := statefile.Read(factsFile(configDir), maxFactsFile)
	if err != nil || data == nil {
		return Facts{}
	}
	var got Facts
	if json.Unmarshal(data, &got) != nil {
		return Facts{}
	}
	return got
}

// saveFacts records f when it differs from the cached facts. It is best
// effort: a lost write costs only a refresh at the next answer.
func saveFacts(configDir string, f Facts) {
	if LoadFacts(configDir) == f {
		return
	}
	data, err := json.Marshal(f)
	if err != nil {
		return
	}
	_ = statefile.Replace(factsFile(configDir), data)
}
