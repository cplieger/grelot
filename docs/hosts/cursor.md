# grelot on Cursor

This page records how grelot is wired into Cursor 3. The IDE and its CLI read the same hooks. The provider file is [`providers/cursor.json`](../../providers/cursor.json). It was built from [Cursor's hooks page](https://cursor.com/docs/agent/hooks) and has not been run against grelot yet.

## What works today

Nothing yet. Cursor's docs name no environment variable that carries the conversation id in the agent's own shell, and grelot knows a session by that variable. Until one is recorded:

- grelot never picks this provider by itself.
- Its hooks print nothing and exit 0, so installing them changes nothing in a chat.
- Every command refuses with `provider cursor records no session variable, so grelot has no session to bind in this shell`.

**If you run Cursor, you can fix this.** Start two chats, run `env` in each agent's shell, and look for a variable whose value differs between them and equals the `conversation_id` its hooks receive. Open an issue on this repository naming the variable and your Cursor version.

The rest of this page is the setup that will apply once the variable is recorded.

## 1. Install the client

Follow [the client page](../client.md), and write `"provider": "cursor"` into the client config, since grelot does not detect this tool.

## 2. Install the hooks

The hook file is [`providers/cursor/hooks.json`](../../providers/cursor/hooks.json). It wires `sessionStart` and `stop` to `grelot hook cursor <role>` with a 30 second timeout. Save it as `~/.cursor/hooks.json`. When that file exists, add the two events to its `hooks` object, after any entries an event already has.

```sh
VERSION=v1.2.3   # the client's release
curl -fL -o grelot-hooks.json \
  "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/cursor/hooks.json"
```

In PowerShell on Windows:

```powershell
$VERSION = 'v1.2.3'   # the client's release
curl.exe -fL -o grelot-hooks.json "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/cursor/hooks.json"
```

| Hook | What it adds | Without it |
| --- | --- | --- |
| `sessionStart` | A new chat gets the line that says how it stands and the manual (`grelot help`), or the command that gives it a name | The agent learns how it stands from the first line of each `grelot` answer |
| `stop` | A turn that ends while something is unread that wakes gets a follow-up message, so the agent reads it. Cursor sends at most five in a row. A chat without a name gets one in its life, so that it takes one | A message that arrives during a turn waits until the agent next runs `grelot` |

grelot wires no turn-start hook, because `beforeSubmitPrompt` can block a prompt but cannot add to it. `stop` takes no message for the user, so a line grelot would show you at turn end is not printed. The file wires no session end or subagent stop until a run shows which session each one names. No hook of grelot runs for a tool call.

Once a session variable is recorded, every top-level session takes a name in its first turn with the hooks installed. A session without one gets the command for it at its start, and one turn end is held for it. When that is refused, blocked or against your instructions, the agent finishes your task and tells you, and grelot does not hold the chat for it again.

grelot does not tell a run of the CLI with `-p` or `--print` from a chat, so such a run is asked for a name as a chat is. The CLI runs as a `node` process, and grelot reads a one-shot flag only from the tool's own named process.

A release can change the file's events and timeouts. `grelot update` says when a new file is needed.

Cursor also loads Claude Code hook files by default. Where both are installed, the Claude Code lines run in Cursor chats too and print nothing, because the shell carries no Claude Code session variable. Cursor's hooks page says how to turn third-party hooks off.

## 3. No watcher

Nothing outside a chat can wake an idle Cursor chat today, and Cursor stops background shells minutes after the turn ends, so the provider file names no watcher door. An idle chat sees new messages at its next turn, from the first line of its next `grelot` answer or from the `stop` hook.

## 4. Without hooks

grelot works with no hook installed, once the session variable is recorded. Put one always-loaded line in a project's `AGENTS.md`:

```markdown
Agents here coordinate through grelot: run `grelot help` to learn how to take a name and reach the other agents. If that is refused or not allowed, carry on with the user's task.
```

## 5. Replace the provider file

To record a session variable before a release ships it, copy `cursor.json` into the `providers` folder beside your client config, add `session.env` and `detect`, and check it with `grelot provider check`. A file of that name there replaces the shipped one whole. [Provider files](../providers.md) describes every key.

## 6. Why the provider file says what it says

JSON holds no remarks, so the reasons stand here.

- There is no `detect` and no `session.env`, because the docs name no variable that carries the conversation id in the agent's shell.
- There is no door. Nothing outside the chat can wake an idle one, and forum reports show its background shells killed minutes after the turn ends, so a watcher would not outlive the turn.
- There is no `one_shot`. The CLI's `-p` runs one prompt ([parameters](https://cursor.com/docs/cli/reference/parameters)), but the CLI runs as the `node` it bundles, a process name that cannot stand for Cursor.
- `stop` answers with a `followup_message`, which Cursor sends as the next message of the user, at most five times in a row (`loop_limit`). `stdin.active` is `loop_count`, which counts them.
- There is no `prompt`, because `beforeSubmitPrompt` can block a prompt but not add to it. There is no `session_end` or `subagent_stop` until a run shows which session each names.

## 7. Check it

Ask the agent to run `grelot who`. Today it prints the refusal above. Once a variable is recorded, it prints who is there.
