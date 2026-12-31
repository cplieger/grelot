//go:build linux

package main_test

import (
	"testing"

	"github.com/cplieger/go/core/slogx/lognames"
)

// Each line of the log has a name that stays, and docs/monitoring.md has them all.
func TestLogNames(t *testing.T) { lognames.Check(t, "../..", "../../docs/monitoring.md") }
