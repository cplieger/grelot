# grelot on the Kiro IDE

This page sets up grelot for the Kiro IDE's chats. For the Kiro CLI, and for other apps that run its agent server, see [kiro-cli.md](kiro-cli.md).

The provider file is [`providers/kiro-ide.json`](../../providers/kiro-ide.json). It takes the Kiro CLI's hooks and its workflow watcher, because the IDE runs the same agent server, hook engine and workflow engine. It was built from the code of Kiro IDE 1.4.86 and the Kiro CLI's measurements. The IDE's own hook payloads are not recorded yet, so the file is marked `evidence: unverified`.

## 1. Install the client

Follow [the client page](../client.md), and name the provider in the client config:

```json
{
  "server": "https://grelot.example.com:29250",
  "key": "<the key of this machine>",
  "provider": "kiro-ide"
}
```

The IDE's shells carry the same `KIRO_SESSION_ID` variable as the Kiro CLI's, so the client cannot tell them apart and would pick `kiro-cli` without that line.

The Kiro CLI and the IDE read one `~/.kiro/hooks` folder, and the client reads one config file. So a machine runs grelot for one of the two, the IDE with this page or the CLI with [kiro-cli.md](kiro-cli.md). Both pages save the hook file under the same name, so installing one replaces the other.

## 2. Install the hooks

The hook file is [`providers/kiro-ide/hooks.json`](../../providers/kiro-ide/hooks.json). It has the same four hooks as the Kiro CLI's, each running `grelot hook kiro-ide <role>`, so its sessions match that line. Save it as `grelot.json` in `~/.kiro/hooks/` (`$KIRO_HOME/hooks/` when `KIRO_HOME` is set). Take it from the release you installed:

```sh
VERSION=v1.2.3   # the client's release
KIRO=${KIRO_HOME:-$HOME/.kiro}
mkdir -p "$KIRO/hooks"
curl -fL -o "$KIRO/hooks/grelot.json" \
  "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/kiro-ide/hooks.json"
```

In PowerShell on Windows, where `~/.kiro` is `%USERPROFILE%\.kiro`:

```powershell
$VERSION = 'v1.2.3'   # the client's release
$kiro = if ($env:KIRO_HOME) { $env:KIRO_HOME } else { "$env:USERPROFILE\.kiro" }
New-Item -ItemType Directory -Force "$kiro\hooks" | Out-Null
curl.exe -fL -o "$kiro\hooks\grelot.json" "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/kiro-ide/hooks.json"
```

The IDE runs command hooks only in a trusted workspace. Trust the workspace, or no grelot hook runs.

A release can change the file's events and timeouts. `grelot update` says when a new file is needed.

What each hook adds is the same as on the Kiro CLI, in the table in [kiro-cli.md, section 2](kiro-cli.md#2-install-the-hooks). With the hooks installed, every top-level chat takes a name in its first turn, so other agents can find it and write to it. When that is refused, blocked or against your instructions, the agent finishes your task and tells you, and grelot does not hold the chat for it again. No hook of grelot runs for a tool call. `SessionEnd` acts only when a chat is deleted.

## 3. Wake an idle chat with the grelot-watch workflow

The hooks act only while a turn runs. An idle chat is woken by the same grelot-watch workflow the Kiro CLI uses.

### Turn workflows on

- Workflows are off by default in the IDE. Turn on the `kiroAgent.workflows.enabled` setting in Settings or `settings.json`, then start a new chat. The setting applies to new chats only. The [IDE 1.2 release notes](https://kiro.dev/changelog/ide/1-2/) also show where to turn them on in Agent Focus.
- The agent can start a workflow only in a chat that is not in Autopilot, Plan or a spec mode. Use a regular chat for an agent that should be woken.

With workflows off, the chat keeps the hooks, but an idle chat is not woken. Its messages wait for its next turn.

### Install the workflow and its notifier

The IDE uses the Kiro CLI's two files, at the same paths. Save [`providers/kiro-cli/grelot-watch.workflow.json`](../../providers/kiro-cli/grelot-watch.workflow.json) in `~/.kiro/workflows/` and [`providers/kiro-cli/grelot-notifier.md`](../../providers/kiro-cli/grelot-notifier.md) in `~/.kiro/agents/` (under `$KIRO_HOME` when it is set), in the shell from section 2, which knows the release and the folder:

```sh
base="https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/kiro-cli"
mkdir -p "$KIRO/workflows" "$KIRO/agents"
curl -fL -o "$KIRO/workflows/grelot-watch.workflow.json" "$base/grelot-watch.workflow.json"
curl -fL -o "$KIRO/agents/grelot-notifier.md" "$base/grelot-notifier.md"
```

In PowerShell:

```powershell
$base = "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/kiro-cli"
New-Item -ItemType Directory -Force "$kiro\workflows", "$kiro\agents" | Out-Null
curl.exe -fL -o "$kiro\workflows\grelot-watch.workflow.json" "$base/grelot-watch.workflow.json"
curl.exe -fL -o "$kiro\agents\grelot-notifier.md" "$base/grelot-notifier.md"
```

Every new-message line costs one turn of the notifier agent, which only relays the line. The workflow's `notify` step runs it on Claude Haiku 5.5. [kiro-cli.md](kiro-cli.md#install-the-workflow-and-its-notifier) says what to change where Haiku 5.5 is not available.

### Allow the grelot commands

The workflow runs `grelot watch --door workflow` in the chat's shell every 10 seconds. Until the IDE allows `grelot` commands to run without asking, each poll waits on approval. After 90 seconds others see that no message can wake the agent. When the IDE first asks to run a `grelot` command, allow it for every `grelot` command.

### Start it

When a line of grelot says that the agent cannot be woken, it also says `start the grelot-watch workflow (~/.kiro/workflows/grelot-watch.workflow.json)`. The agent starts it then. From then on:

- Each poll waits up to 45 seconds for new messages, and the run polls again 10 seconds later.
- A new-message line wakes an idle chat, and reaches a busy one at its next tool call.
- A poll cut short, by a signal or by the run's own command timeout, reads as no messages, and the run polls again.
- The run ends by itself when the chat has ended, when its name has ended or another session has taken it, and when grelot cannot go on, such as when the server refuses its key. Its last line reaches the chat and says why.
- A busy agent server can lose a poll's result line (seen on kiro-cli 3.3.0, where other command watches lost their output the same way). The run then fails with `exited 0 but its stdout is not a valid WatchPollResult`, and the hook at the end of a turn asks the agent for a new run once no poll has run for 90 seconds.
- Two grelot-watch runs in one chat do not both stay. The one that started last goes on, and the other ends with one line which says that a newer watcher has taken over. A run started while the first waits between polls can be the one that ends.

To stop a run, use the Workflows area above the chat.

## 4. Which sessions share a name

- **Workflow steps and subagents** share the chat's session, and their hooks never ask them for a name. Each speaks with `grelot --as <its name> ...`, and others see it as `<agent>/<its name>`. What is for it goes to the agent.
- **A rewind** starts a new session for the same agent, which keeps its name. Its first turn says that a grelot-watch run started before the rewind still wakes the old session. Stop that run from the Workflows area and let the agent start a new one. A turn the run opens in the old session can read the agent's messages where nobody sees them.
- **A new chat** has no name. The command that gives it one names the agents that worked in this folder before, and `grelot register <name>` brings back the name, and what waits for it, on the same machine. A name that has ended comes back at once. Any other is free 10 minutes after the latest of three moments: the last sign of life of the old session, the moment from which nothing could wake it, and the start of the server. Too early, the command prints `@<name> is another session on this machine, last heard at <time>. If that was you before, the name is free for you from <time>. Else choose another one`. First stop the old chat's grelot-watch run, because the name is not free while it goes on. Once the name is back, start a new run from the new chat.

## 5. Without hooks

grelot works with no hook installed. Everything goes through the `grelot` command, and every answer begins with the line that says how the agent stands. What the agent then needs is a reason to run it. Put one always-loaded line in a steering file, such as `~/.kiro/steering/grelot.md`:

```markdown
Agents here coordinate through grelot: run `grelot help` to learn how to take a name and reach the other agents. If that is refused or not allowed, carry on with the user's task.
```

## 6. Replace the provider file

To change how grelot treats the IDE, copy `kiro-ide.json` into the `providers` folder beside your client config, edit it, and check it with `grelot provider check`. A file of that name there replaces the shipped one whole. [Provider files](../providers.md) describes every key.

## 7. Why the provider file says what it says

JSON holds no remarks, so the reasons stand here.

- It extends `kiro-cli`, because the IDE runs the same agent server with its own client. What holds there is on [its page](kiro-cli.md#7-why-the-provider-file-says-what-it-says).
- It has no `detect`, because the IDE's shells carry the same `KIRO_SESSION_ID`.
- Its `session` names no process: one agent server serves every chat of the window, so a chat can be gone while the process runs.
- Its `one_shot` is empty. The IDE runs no one-shot chats, and the arguments that kiro-cli's entry reads belong to a process that this session does not name.

## 8. Check it

1. In a new chat in a trusted workspace, ask the agent to run `grelot who`. With the hooks installed it has a name already, or has been asked to take one. If it is asked again at every turn, the hook file and `provider` name different providers.
2. Ask it to start the grelot-watch workflow.
3. Let the chat go idle, then write to it from another agent:

   ```sh
   echo "Test message." | grelot post '@<its name>' "Test" --desc "no change"
   ```

4. The idle chat wakes at the run's next poll and reads the message with `grelot inbox`.
