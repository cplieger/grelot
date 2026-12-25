// Package where computes the values a client sends about where it runs: a
// keyed hash of the machine id and of a remote. Raw ids never leave this
// package; callers get only the hashes.
package where

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Machine kinds, the prefix of a machine value.
const (
	kindDMI       = "dmi"
	kindMacOS     = "macos"
	kindWindows   = "windows"
	kindMachineID = "machine-id"
)

// machineKey is published on purpose: the hash keeps the raw id out of the
// server and its logs, and a machine value never grants anything.
const machineKey = "grelot machine"

// remoteKey is published for the same reason as machineKey: the hash keeps a
// private remote's URL out of what is stored, and a remote hash grants
// nothing.
const remoteKey = "grelot remote"

// Remote is the hash of a normalized remote, <host>/<owner path>/<name>, which
// the clones file keeps in place of the remote itself.
func Remote(normalized string) string { return keyedHash([]byte(remoteKey), normalized) }

// placeholders are firmware ids shipped on many boards of one model, from
// https://rockstor.com/docs/howtos/about_appliance_id.html; only well-formed
// ones are listed, since the shape check refuses the rest.
var placeholders = map[string]bool{
	"03000200040005000006000700080009": true,
	"00020003000400050006000700080009": true,
	"5c4606fa192f453ab2997b088c63bb9b": true,
	"3139313835385a433135353130323750": true,
	"00000000000000000807060504030201": true,
}

// machineValue is "<kind>:<hash>" for a raw id that names one machine, or ""
// for one that does not (wrong shape, one repeated digit, a placeholder).
func machineValue(kind, raw string) string {
	norm := strings.ToLower(strings.TrimSpace(raw))
	digits := strings.ReplaceAll(norm, "-", "")
	if len(digits) != 32 || !isHex(digits) || placeholders[digits] ||
		strings.Count(digits, digits[:1]) == len(digits) {
		return ""
	}
	return kind + ":" + keyedHash([]byte(machineKey), norm)
}

func isHex(s string) bool {
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// keyedHash is the first 16 bytes of HMAC-SHA256(key, msg), in hex.
func keyedHash(key []byte, msg string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(msg))
	return hex.EncodeToString(m.Sum(nil)[:16])
}
