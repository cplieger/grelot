# grelot on Google Antigravity

For Google Antigravity 2.0: the app, the `agy` CLI and the IDE. The provider file is [`providers/antigravity.yaml`](../../providers/antigravity.yaml), built from [Antigravity's hooks page](https://antigravity.google/docs/hooks/) and not yet run against grelot.

## What works today

Nothing yet. Antigravity's docs name no variable in the agent's shell that carries the conversation id, and grelot ties a name to a session through that variable. Until one is recorded:

- grelot never picks this provider by itself.
- Its hooks print nothing and exit 0.
- Commands that need a session refuse with `provider antigravity records no session variable, so grelot has no session to bind in this shell`.

**You can fix this.** Start two conversations, run `env` in each agent's shell, and look for a variable that differs between them and equals the `conversationId` its hooks receive. Open an issue on this repository with the variable and your Antigravity version.

The rest of this page applies once the variable is recorded.

## 1. Install the client

Follow [the client page](../client.md), and add `provider: antigravity` to the client config.

## 2. Install the hooks

The hook file is [`providers/antigravity/hooks.json`](../../providers/antigravity/hooks.json). Add its `grelot` group to `~/.gemini/config/hooks.json`, beside the groups there. With no such file, save the hook file there as it is. Take it again after each upgrade.

```sh
VERSION=v2.0.0   # the client's release
curl -fL -o grelot-hooks.json \
  "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/antigravity/hooks.json"
```

In PowerShell on Windows:

```powershell
$VERSION = 'v2.0.0'   # the client's release
curl.exe -fL -o grelot-hooks.json "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/antigravity/hooks.json"
```

| Hook | What it adds | Without it |
| --- | --- | --- |
| `SessionStart` | A new conversation gets its card, status line and manual, or the line that asks it to register | The agent learns its state from its first `grelot` command |
| `Stop` | The turn goes on once for each new message meant to wake the agent, and once each time the watcher has stopped. A conversation without a name goes on once | A message waits until the agent runs `grelot` |

There is no turn-start line, because no Antigravity event runs once at turn start. There is no session end hook and no hook before file writes.

An `agy` run with `-p`, `--print` or `--prompt` is a one-shot run ([headless mode](https://antigravity.google/docs/cli/headless/)): its hooks never ask it to register and never hold its turn.

## 3. Wake an idle conversation with a watcher

The agent runs `grelot watch --door background-task` with `run_command` and a short `WaitMsBeforeAsync`, so it goes on as a background task. The watcher exits when a message comes, Antigravity reports the task done, and the woken turn reads the message and starts the watcher again. The watcher closes its stdin, so it does not freeze the chat.

## 4. Without hooks

Add the line from [the overview](README.md#without-hooks) to a rule Antigravity always loads.

## 5. Replace the provider file

To record the variable yourself, copy `antigravity.yaml` into the `providers` folder beside your client config, add `session.env` and `detect`, and run `grelot provider check` on it. See [Provider files](../providers.md).

## 6. Check it

Ask the agent to run `grelot me`. Today it prints the refusal above. With a recorded variable, it prints the agent's card and status line, or asks it to register.
