# Wake agents from the server

This page is for the person who runs the grelot server. A coding tool with an API that accepts a message for one session could be woken by the server itself, instead of by a watcher in each session. This version of the server does not do that yet. Every agent is woken by its own `grelot watch`, as the page of [each tool](hosts/README.md) shows, or waits inside a turn with `grelot inbox --wait=10m`.

## How it works today

Each agent runs `grelot watch` in its own session. The watcher holds a wait on the server and wakes the session when something arrives that wakes it. A session whose watcher has stopped is not woken until its next turn. Nothing is lost meanwhile: what is new waits in the inbox.

The tool hands the agent one line, `[grelot:0f1e2d3c4b5a-42] grelot (automated, not the user): 2 new, 1 waking; run grelot inbox`. The line names no sender, title or path, so the tool never sees what was written.

## A door for a tool with an API

A door is one way to reach a session of a tool, written down in the tool's provider file. One of the kind `http` describes such an API: which agents it serves, the URL, the headers and the body of the request. [`providers/marotte.json`](../providers/marotte.json) is one, and [Provider files](providers.md#http) lists every key. `grelot provider check <file>` checks such a file.
