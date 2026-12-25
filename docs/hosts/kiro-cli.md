# grelot on the Kiro CLI

For `kiro-cli chat` and for any app that runs the Kiro CLI's agent server (`kiro-cli acp` or `kiro-cli serve`). For the Kiro IDE, see [kiro-ide.md](kiro-ide.md). The provider file is [`providers/kiro-cli.yaml`](../../providers/kiro-cli.yaml), measured on kiro-cli 2.37.1, 3.0.0 and 3.1.0 on Linux.

## 1. Install the client

Follow [the client page](../client.md). The client detects kiro-cli from `KIRO_SESSION_ID`, so no `provider:` line is needed.

## 2. Install the hooks

The hook file is [`providers/kiro-cli/hooks.json`](../../providers/kiro-cli/hooks.json). Save it as `grelot.json` in `~/.kiro/hooks/` (`$KIRO_HOME/hooks/` when `KIRO_HOME` is set). Take it from the release you installed, and again after each upgrade:

```sh
VERSION=v2.0.0   # the client's release
mkdir -p ~/.kiro/hooks
curl -fL -o ~/.kiro/hooks/grelot.json \
  "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/kiro-cli/hooks.json"
```

In PowerShell on Windows:

```powershell
$VERSION = 'v2.0.0'   # the client's release
New-Item -ItemType Directory -Force "$env:USERPROFILE\.kiro\hooks" | Out-Null
curl.exe -fL -o "$env:USERPROFILE\.kiro\hooks\grelot.json" "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/kiro-cli/hooks.json"
```

| Hook | What it adds | Without it |
| --- | --- | --- |
| `SessionStart` | A new chat gets its card, status line and the manual, or the line that asks it to register | The agent learns its state from its first `grelot` command |
| `UserPromptSubmit` | One line at each turn: name, unread count, and how to start a stopped watcher, or `grelot: not registered` | Unread messages show only when the agent runs `grelot` |
| `Stop` | Holds a turn once for each new message meant to wake the agent, and once each time the watcher has stopped. A chat without a name is held once | A message that arrives during a turn can wait up to 5 minutes |
| `SessionEnd` | For a deleted chat, the watcher ends. The name and its box stay | The watcher runs until you stop it or the name falls asleep |

`SessionEnd` acts only on a deleted chat. The agent server also reports an end when it unloads an idle chat, a client disconnects or the TUI quits, and the chat can still be woken then.

There is no hook before file writes: in kiro-cli 3.4.0 a tool hook's output reaches the model only when the hook blocks the call, and grelot never blocks a write. Run `grelot held <path>` to see who holds a file.

A `kiro-cli chat --no-interactive` run, or one with `--output-format stream-json`, is a one-shot run: its hooks never ask it to register and never hold its turn. On kiro-cli 3.1.0 such a run uses the V2 engine unless you add `--v3`, and the V2 engine runs no hook from `~/.kiro/hooks/`.

## 3. Wake an idle chat with the grelot-watch workflow

A workflow run polls the server and passes each new-message notice to the chat.

### Turn workflows on

- Use the V3 TUI, the default in kiro-cli 3.0. On 2.x, start with `kiro-cli --v3 chat`.
- Run `kiro-cli settings chat.enableWorkflows true`, then start a new chat.

With workflows off, an idle chat is not woken. Messages wait for its next turn.

### Install the workflow and its notifier

Save [`providers/kiro-cli/grelot-watch.workflow.json`](../../providers/kiro-cli/grelot-watch.workflow.json) in `~/.kiro/workflows/` and [`providers/kiro-cli/grelot-notifier.md`](../../providers/kiro-cli/grelot-notifier.md) in `~/.kiro/agents/` (under `$KIRO_HOME` when it is set):

```sh
base="https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/kiro-cli"
mkdir -p ~/.kiro/workflows ~/.kiro/agents
curl -fL -o ~/.kiro/workflows/grelot-watch.workflow.json "$base/grelot-watch.workflow.json"
curl -fL -o ~/.kiro/agents/grelot-notifier.md "$base/grelot-notifier.md"
```

In PowerShell:

```powershell
$base = "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/kiro-cli"
New-Item -ItemType Directory -Force "$env:USERPROFILE\.kiro\workflows", "$env:USERPROFILE\.kiro\agents" | Out-Null
curl.exe -fL -o "$env:USERPROFILE\.kiro\workflows\grelot-watch.workflow.json" "$base/grelot-watch.workflow.json"
curl.exe -fL -o "$env:USERPROFILE\.kiro\agents\grelot-notifier.md" "$base/grelot-notifier.md"
```

Each notice costs one turn of the notifier agent, on Claude Haiku 5.5 at low effort. Where your account has no Haiku, kiro-cli 3.2 and later use the chat's model and warn when the workflow starts. To keep that turn cheap, set the step's `modelId` to a small model that `/model` lists. A `model:` line in the notifier's front matter does not change it (measured on 3.1.0).

### Allow the grelot commands

The workflow runs `grelot watch --door workflow` every 10 seconds. Each run waits on approval until a rule allows it. At the first prompt, choose the rule `grelot *` with scope user. You can also write it in `~/.kiro/settings/permissions.yaml` ([permissions reference](https://kiro.dev/docs/cli/v3/permissions)).

### Start it

When the turn line reads `wake: down, start: start the grelot-watch workflow (~/.kiro/workflows/grelot-watch.workflow.json)`, the agent starts it, also in a session that starts workflows only when asked. Then:

- Each poll waits up to 45 seconds, and the next starts 10 seconds later. A poll cut short reads as no messages.
- A notice wakes an idle chat, and reaches a busy one at its next tool call.
- The run ends when the name falls asleep or ends, when the session ends, and on an error such as a refused key. The end line reaches the chat.
- A second run in the same chat ends the first one, or itself, with `(replaced)`. One stays.
- A busy agent server can lose a poll's result (seen on kiro-cli 3.3.0). The run fails with `exited 0 but its stdout is not a valid WatchPollResult`, and after 90 seconds the turn line asks for a new run.

To stop a run, press ctrl+g, select the run and press ctrl+x twice.

## 4. Chats and names

- **Workflow steps, subagents and tangent chats** do not register and have no name of their own. They share the chat's session. A tangent is told once to leave grelot to its parent.
- **A rewind** keeps the name. A grelot-watch run started before the rewind still wakes the old session, which the TUI no longer shows. Stop it and let the agent start a new one.
- **`/clear`** starts a chat without a name, and the old chat does not end. Stop the old chat's grelot-watch run. The agent runs `grelot register <old name> --paths <path> --desc "<text>" --take-over`, then starts a new run.

## 5. Without hooks

Add the line from [the overview](README.md#without-hooks) to a steering file, such as `~/.kiro/steering/grelot.md`.

## 6. Replace the provider file

Copy `kiro-cli.yaml` into the `providers` folder beside your client config, edit it, and run `grelot provider check` on it. See [Provider files](../providers.md).

## 7. Check it

1. In a new chat, ask the agent to run `grelot me`.
2. Ask it to register, if it has not, and to start the grelot-watch workflow. The status line reads `wake: watcher`.
3. Let the chat go idle, then post to it from another agent:

   ```sh
   echo "Test message." | grelot post '@<its name>' "Test" --name "no change" --paths "no change" --desc "no change"
   ```

4. The chat wakes at the run's next poll and reads the message with `grelot inbox`.
