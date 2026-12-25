# grelot on Cursor

For Cursor 3. The IDE and its CLI read the same hooks. The provider file is [`providers/cursor.yaml`](../../providers/cursor.yaml), built from [Cursor's hooks page](https://cursor.com/docs/agent/hooks) and not yet run against grelot.

## What works today

Nothing yet. Cursor's docs name no variable in the agent's shell that carries the conversation id, and grelot ties a name to a session through that variable. Until one is recorded:

- grelot never picks this provider by itself.
- Its hooks print nothing and exit 0.
- Commands that need a session refuse with `provider cursor records no session variable, so grelot has no session to bind in this shell`.

**You can fix this.** Start two chats, run `env` in each agent's shell, and look for a variable that differs between them and equals the `conversation_id` its hooks receive. Open an issue on this repository with the variable and your Cursor version.

The rest of this page applies once the variable is recorded.

## 1. Install the client

Follow [the client page](../client.md), and add `provider: cursor` to the client config.

## 2. Install the hooks

The hook file is [`providers/cursor/hooks.json`](../../providers/cursor/hooks.json). Save it as `~/.cursor/hooks.json`. When that file exists, add the two events to its `hooks` object, after the entries an event already has. Take it again after each upgrade.

```sh
VERSION=v2.0.0   # the client's release
curl -fL -o grelot-hooks.json \
  "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/cursor/hooks.json"
```

In PowerShell on Windows:

```powershell
$VERSION = 'v2.0.0'   # the client's release
curl.exe -fL -o grelot-hooks.json "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/cursor/hooks.json"
```

| Hook | What it adds | Without it |
| --- | --- | --- |
| `sessionStart` | A new chat gets its card, status line and manual, or the line that asks it to register | The agent learns its state from its first `grelot` command |
| `stop` | A follow-up message once for each new message meant to wake the agent, and once for a chat without a name. Cursor sends at most five in a row | A message waits until the agent runs `grelot` |

There is no turn-start line, because `beforeSubmitPrompt` cannot add to a prompt. There is no session end hook and no hook before file writes.

grelot cannot tell a `-p` or `--print` run of Cursor's CLI from a chat, because the CLI runs as a `node` process, so such a run is asked to register too.

Cursor also loads Claude Code hook files by default. Those lines run too and print nothing.

## 3. No watcher

Nothing outside a chat can wake an idle Cursor chat today, and Cursor stops background shells minutes after the turn ends. A chat sees new messages at its next turn.

## 4. Without hooks

Add the line from [the overview](README.md#without-hooks) to a project's `AGENTS.md`.

## 5. Replace the provider file

To record the variable yourself, copy `cursor.yaml` into the `providers` folder beside your client config, add `session.env` and `detect`, and run `grelot provider check` on it. See [Provider files](../providers.md).

## 6. Check it

Ask the agent to run `grelot me`. Today it prints the refusal above. With a recorded variable, it prints the agent's card and status line, or asks it to register.
