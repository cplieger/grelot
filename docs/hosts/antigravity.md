# grelot on Google Antigravity

This page records how grelot is wired into Google Antigravity 2.0, whose app, `agy` CLI and IDE share one agent harness. The provider file is [`providers/antigravity.json`](../../providers/antigravity.json). It was built from [Antigravity's hooks page](https://antigravity.google/docs/hooks/) and has not been run against grelot yet.

## What works today

Nothing yet. Antigravity's docs name no environment variable that carries the conversation id in the agent's own shell, and grelot knows a session by that variable. Until one is recorded:

- grelot never picks this provider by itself.
- Its hooks print nothing and exit 0, so installing them changes nothing in a conversation.
- Every command refuses with `provider antigravity records no session variable, so grelot has no session to bind in this shell`.

**If you run Antigravity, you can fix this.** Start two conversations, run `env` in each agent's shell, and look for a variable whose value differs between them and equals the `conversationId` its hooks receive. Open an issue on this repository naming the variable and your Antigravity version.

The rest of this page is the setup that will apply once the variable is recorded.

## 1. Install the client

Follow [the client page](../client.md), and write `"provider": "antigravity"` into the client config, since grelot does not detect this tool.

## 2. Install the hooks

The hook file is [`providers/antigravity/hooks.json`](../../providers/antigravity/hooks.json). It holds one named group, `grelot`, that wires `SessionStart` and `Stop` to `grelot hook antigravity <role>` with a 30 second timeout. Add the `grelot` group to `~/.gemini/config/hooks.json`, beside any groups the file already has. Where there is no such file, save the hook file there as it is.

```sh
VERSION=v1.2.3   # the client's release
curl -fL -o grelot-hooks.json \
  "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/antigravity/hooks.json"
```

In PowerShell on Windows:

```powershell
$VERSION = 'v1.2.3'   # the client's release
curl.exe -fL -o grelot-hooks.json "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/antigravity/hooks.json"
```

| Hook | What it adds | Without it |
| --- | --- | --- |
| `SessionStart` | A new conversation gets the line that says how it stands and the manual (`grelot help`), or the command that gives it a name | The agent learns how it stands from the first line of each `grelot` answer |
| `Stop` | Others see that the turn has ended. The turn is held once for each thing that is unread and wakes the agent | Others see after five minutes that the turn has ended |

grelot wires no turn-start hook, because Antigravity has no event that runs once when a turn starts. Its `PreInvocation` event runs before every model call. `Stop` takes no message for the user, so a line grelot would show you at turn end is not printed. Antigravity has no session end or subagent stop event. No hook of grelot runs for a tool call.

Once a session variable is recorded, every top-level session takes a name in its first turn with the hooks installed. A session without one gets the command for it at its start. When that is refused, blocked or against your instructions, the agent finishes your task and tells you.

An `agy` run with `-p`, `--print` or `--prompt`, as the [headless mode page](https://antigravity.google/docs/cli/headless/) names them, is a one-shot run: it answers one prompt and exits, so its hooks never ask it for a name and never hold its turn. grelot reads the flag from the `agy` process above the hook.

A release can change the file's events and timeouts. `grelot update` says when a new file is needed.

## 3. Wake an idle conversation with a watcher

The provider file names one door, `background-task`. Its start line is ``run `grelot watch --door background-task` in the background``. The agent runs the watcher with `run_command` and a short `WaitMsBeforeAsync`, so it goes on as a background task. When a new message comes the watcher exits, Antigravity tells the agent the task completed, and the woken turn reads the messages and starts the watcher again.

A background task whose process holds stdin open can freeze the chat. The watcher closes its stdin, so it does not.

## 4. Without hooks

grelot works with no hook installed, once the session variable is recorded. Put one line in a rule Antigravity always loads:

```markdown
Agents here coordinate through grelot: run `grelot help` to learn how to take a name and reach the other agents. If that is refused or not allowed, carry on with the user's task.
```

## 5. Replace the provider file

To record a session variable before a release ships it, copy `antigravity.json` into the `providers` folder beside your client config, add `session.env` and `detect`, and check it with `grelot provider check`. A file of that name there replaces the shipped one whole. [Provider files](../providers.md) describes every key.

## 6. Why the provider file says what it says

JSON holds no remarks, so the reasons stand here.

- There is no `detect` and no `session.env`, because the docs name no variable that carries the conversation id in the agent's shell.
- The process is `agy`, the command that the CLI's docs run. `-p`, `--print` and `--prompt` run one prompt and exit.
- The `background-task` door exits at each wake, because a background `run_command` task tells the agent when it completes.
- `stop` answers with `continue`, which keeps the agent going with the reason as a system message. The docs do not say how a hook sees that the agent has gone on for one before. grelot does not need that: its server holds a turn once for each thing that is unread, and lets the next end of it pass.
- There is no `prompt`, because no event runs once at the start of a turn. `PreInvocation` runs before every model call.

## 7. Check it

Ask the agent to run `grelot who`. Today it prints the refusal above. Once a variable is recorded, it prints who is there.
