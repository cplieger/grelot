// Package transport holds the lines that wake an agent, and what became of one that was sent.
package transport

import (
	"fmt"
	"regexp"
	"strconv"
)

// from is how every such line begins: some tools give it to the agent with the voice of the
// user.
const from = "grelot (automated, not the user): "

// SignalLine is the one line for a wake: its word, how much is new and how much of that
// wakes. It names nobody, and nothing that another agent wrote.
func SignalLine(wake string, all, waking int) string {
	return fmt.Sprintf("[grelot:%s] %s%d new, %d waking; run grelot inbox", wake, from, all, waking)
}

// EndLine is the line of a watcher before it stops, with the reason in words of grelot's own.
func EndLine(why string) string { return "[grelot:end] " + from + "this watcher stopped: " + why }

var signalRE = regexp.MustCompile(`^\[grelot:([0-9a-z]+-[0-9]+)\] .*: ([0-9]+) new, ([0-9]+) waking; run grelot inbox$`)

// WakeOf is the word of the wake that a line is about, "" for any other text.
func WakeOf(line string) string {
	m := signalRE.FindStringSubmatch(line)
	if m == nil {
		return ""
	}
	all, err1 := strconv.Atoi(m[2])
	waking, err2 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || SignalLine(m[1], all, waking) != line {
		return ""
	}
	return m[1]
}

// TestLine is what a person sends to see whether a connection works.
const TestLine = "[grelot:test] " + from + "a person tests the connection of the server to this tool. There is nothing to do"
