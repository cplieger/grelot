# grelot on GitHub Copilot CLI

The provider file is [`providers/copilot-cli.yaml`](../../providers/copilot-cli.yaml), built from the [Copilot CLI hooks reference](https://docs.github.com/en/copilot/reference/copilot-cli-reference/cli-hooks-reference) and not yet run against grelot.

## What works today

Nothing yet. Copilot CLI's docs name no variable in the agent's shell that carries the session id, and grelot ties a name to a session through that variable. Until one is recorded:

- grelot never picks this provider by itself.
- Its hooks print nothing and exit 0.
- Commands that need a session refuse with `provider copilot-cli records no session variable, so grelot has no session to bind in this shell`.

**You can fix this.** Start two sessions, run `env` in each agent's shell, and look for a variable that differs between them and equals the `sessionId` its hooks receive. Open an issue on this repository with the variable and your Copilot CLI version.

The rest of this page applies once the variable is recorded.

## 1. Install the client

Follow [the client page](../client.md), and add `provider: copilot-cli` to the client config.

## 2. Install the hooks

The hook file is [`providers/copilot-cli/hooks.json`](../../providers/copilot-cli/hooks.json). Save it as `grelot.json` in `~/.copilot/hooks/` (`%USERPROFILE%\.copilot\hooks\` on Windows, or `$COPILOT_HOME/hooks/`). Take it again after each upgrade.

```sh
VERSION=v2.0.0   # the client's release
mkdir -p ~/.copilot/hooks
curl -fL -o ~/.copilot/hooks/grelot.json \
  "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/copilot-cli/hooks.json"
```

In PowerShell on Windows:

```powershell
$VERSION = 'v2.0.0'   # the client's release
New-Item -ItemType Directory -Force "$env:USERPROFILE\.copilot\hooks" | Out-Null
curl.exe -fL -o "$env:USERPROFILE\.copilot\hooks\grelot.json" "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/copilot-cli/hooks.json"
```

| Hook | What it adds | Without it |
| --- | --- | --- |
| `sessionStart` | A new or resumed session gets its card, status line and manual, or the line that asks it to register | The agent learns its state from its first `grelot` command |
| `agentStop` | Holds a turn once for each new message meant to wake the agent, and once each time the watcher has stopped. A session without a name is held once | A message waits until the agent runs `grelot` |

There is no turn-start line, because Copilot CLI drops a command hook's output on `userPromptSubmitted`. There is no session end hook and no hook before file writes.

A run with `-p` or `--prompt` is a one-shot run ([command reference](https://docs.github.com/en/copilot/reference/copilot-cli-reference/cli-command-reference)): its hooks never ask it to register and never hold its turn. A prompt piped in also runs once, but grelot cannot tell, so that run is asked as a session is.

Copilot CLI also reads a repository's `.claude/settings.json`. Claude Code hook lines there run too and print nothing.

## 3. Wake an idle session with a watcher

The agent runs `grelot watch --door async-shell` with mode async, as an attached shell. A detached shell's exit does not wake the session. The watcher exits when a message comes, and the woken turn reads it and starts the watcher again. While it runs the status line shows Working, and a prompt you type meanwhile can cancel the turn its exit starts.

## 4. Without hooks

Add the line from [the overview](README.md#without-hooks) to a project's `AGENTS.md`.

## 5. Replace the provider file

To record the variable yourself, copy `copilot-cli.yaml` into the `providers` folder beside your client config, add `session.env` and `detect`, and run `grelot provider check` on it. See [Provider files](../providers.md).

## 6. Check it

Ask the agent to run `grelot me`. Today it prints the refusal above. With a recorded variable, it prints the agent's card and status line, or asks it to register.
