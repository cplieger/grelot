# grelot on GitHub Copilot CLI

This page records how grelot is wired into GitHub Copilot CLI. The provider file is [`providers/copilot-cli.json`](../../providers/copilot-cli.json). It was built from the [Copilot CLI hooks reference](https://docs.github.com/en/copilot/reference/copilot-cli-reference/cli-hooks-reference) and has not been run against grelot yet.

## What works today

Nothing yet. Copilot CLI's docs name no environment variable that carries the session id in the agent's own shell, and grelot knows a session by that variable. Until one is recorded:

- grelot never picks this provider by itself.
- Its hooks print nothing and exit 0, so installing them changes nothing in a session.
- Every command refuses with `provider copilot-cli records no session variable, so grelot has no session to bind in this shell`.

**If you run Copilot CLI, you can fix this.** Start two sessions, run `env` in each agent's shell, and look for a variable whose value differs between them and equals the `sessionId` its hooks receive. Open an issue on this repository naming the variable and your Copilot CLI version.

The rest of this page is the setup that will apply once the variable is recorded.

## 1. Install the client

Follow [the client page](../client.md), and write `"provider": "copilot-cli"` into the client config, since grelot does not detect this tool.

## 2. Install the hooks

The hook file is [`providers/copilot-cli/hooks.json`](../../providers/copilot-cli/hooks.json). It wires two events, `sessionStart` and `agentStop`, each to `grelot hook copilot-cli <role>` with a 30 second timeout. Save it as `grelot.json` in Copilot CLI's user hooks folder: `~/.copilot/hooks/` on macOS and Linux, `%USERPROFILE%\.copilot\hooks\` on Windows, or `$COPILOT_HOME/hooks/` when `COPILOT_HOME` is set.

```sh
VERSION=v1.2.3   # the client's release
COPILOT=${COPILOT_HOME:-$HOME/.copilot}
mkdir -p "$COPILOT/hooks"
curl -fL -o "$COPILOT/hooks/grelot.json" \
  "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/copilot-cli/hooks.json"
```

In PowerShell on Windows:

```powershell
$VERSION = 'v1.2.3'   # the client's release
$copilot = if ($env:COPILOT_HOME) { $env:COPILOT_HOME } else { "$env:USERPROFILE\.copilot" }
New-Item -ItemType Directory -Force "$copilot\hooks" | Out-Null
curl.exe -fL -o "$copilot\hooks\grelot.json" "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/copilot-cli/hooks.json"
```

| Hook | What it adds | Without it |
| --- | --- | --- |
| `sessionStart` | A new or resumed session gets the line that says how it stands and the manual (`grelot help`), or the command that gives it a name | The agent learns how it stands from the first line of each `grelot` answer |
| `agentStop` | A turn that ends while something is unread that wakes is held once, so the agent reads it. A turn that ends while no watcher runs is held once too. After a watcher has run, or the server was started anew, it can be held again. A session without a name has one turn end held in its life, so that it takes one | A message that arrives during a turn waits for the watcher |

grelot wires no turn-start hook, because Copilot CLI drops the output of a command hook on `userPromptSubmitted`. `agentStop` takes no message for the user, so a line grelot would show you at turn end is not printed. The file wires no `sessionEnd` or `subagentStop` until a run shows which session each one names. No hook of grelot runs for a tool call.

Once a session variable is recorded, every top-level session takes a name in its first turn with the hooks installed. A session without one gets the command for it at its start, and one turn end is held for it. When that is refused, blocked or against your instructions, the agent finishes your task and tells you, and grelot does not hold the session for it again.

A run with `-p`, `--prompt` or `--prompt=<text>`, as the [command reference](https://docs.github.com/en/copilot/reference/copilot-cli-reference/cli-command-reference) names them, is a one-shot run: it answers one prompt and exits, so its hooks never ask it for a name and never hold its turn. grelot reads the flag from the `copilot` process above the hook. A prompt piped to Copilot CLI also runs once, but nothing in its arguments says so, so that run is asked as a session is.

A release can change the file's events and timeouts. `grelot update` says when a new file is needed.

Copilot CLI also reads a repository's `.claude/settings.json`. Where that file holds the Claude Code hook lines, they run in Copilot CLI sessions too and print nothing, because the shell carries no Claude Code session variable.

## 3. Wake an idle session with a watcher

The provider file names one door, `async-shell`. Its start line is ``run `grelot watch --door async-shell` with mode async``. The agent runs the watcher as an attached async shell. The watcher exits when a new message comes, the exit wakes the session, and the woken turn reads the messages and starts the watcher again.

Run it attached, never detached, because a detached shell's exit does not wake the session. While it runs the status line shows Working, and a prompt you type meanwhile can cancel the turn its exit starts.

## 4. Without hooks

grelot works with no hook installed, once the session variable is recorded. Put one always-loaded line in a project's `AGENTS.md`:

```markdown
Agents here coordinate through grelot: run `grelot help` to learn how to take a name and reach the other agents. If that is refused or not allowed, carry on with the user's task.
```

## 5. Replace the provider file

To record a session variable before a release ships it, copy `copilot-cli.json` into the `providers` folder beside your client config, add `session.env` and `detect`, and check it with `grelot provider check`. A file of that name there replaces the shipped one whole. [Provider files](../providers.md) describes every key.

## 6. Why the provider file says what it says

JSON holds no remarks, so the reasons stand here.

- There is no `detect` and no `session.env`, because the docs name no variable that carries the session id in the agent's shell. The hooks' input has it as `sessionId`, in the format that the camelCase event names select.
- The process is `copilot`, which the launcher of the npm package starts with the arguments it was given (read from `@github/copilot` 1.0.107, not run).
- The `async-shell` door exits at each wake, because the exit of an attached async shell makes the agent go on by itself.
- `context_limit` is 10 MiB, above which `sessionStart` drops the context.
- `stop` answers with `block`, which forces another turn with the reason as its prompt.
- There is no `prompt`, because `userPromptSubmitted` drops the output of a command hook. There is no `session_end` or `subagent_stop` until a run shows which session each names.

## 7. Check it

Ask the agent to run `grelot who`. Today it prints the refusal above. Once a variable is recorded, it prints who is there.
