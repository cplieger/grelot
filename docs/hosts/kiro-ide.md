# grelot on the Kiro IDE

For the Kiro IDE's chats. The IDE runs the Kiro CLI's agent server, so it takes the CLI's hooks and workflow. The provider file is [`providers/kiro-ide.yaml`](../../providers/kiro-ide.yaml). It was built from the code of Kiro IDE 1.4.86 and the CLI's measurements and has not been run in the IDE, so it is marked `evidence: unverified`.

## 1. Install the client

Follow [the client page](../client.md), and add this line to the client config:

```yaml
provider: kiro-ide
```

Without it the client picks `kiro-cli`, because both set `KIRO_SESSION_ID`.

The CLI and the IDE share `~/.kiro/hooks` and one client config. So a machine runs grelot for one of the two, this page or [kiro-cli.md](kiro-cli.md). Installing one hook file replaces the other.

## 2. Install the hooks

The hook file is [`providers/kiro-ide/hooks.json`](../../providers/kiro-ide/hooks.json). Save it as `grelot.json` in `~/.kiro/hooks/` (`$KIRO_HOME/hooks/` when `KIRO_HOME` is set). Take it from the release you installed, and again after each upgrade:

```sh
VERSION=v2.0.0   # the client's release
mkdir -p ~/.kiro/hooks
curl -fL -o ~/.kiro/hooks/grelot.json \
  "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/kiro-ide/hooks.json"
```

In PowerShell on Windows:

```powershell
$VERSION = 'v2.0.0'   # the client's release
New-Item -ItemType Directory -Force "$env:USERPROFILE\.kiro\hooks" | Out-Null
curl.exe -fL -o "$env:USERPROFILE\.kiro\hooks\grelot.json" "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/kiro-ide/hooks.json"
```

The IDE runs command hooks only in a trusted workspace.

The four hooks do what they do on the Kiro CLI, see [kiro-cli.md, section 2](kiro-cli.md#2-install-the-hooks).

## 3. Wake an idle chat with the grelot-watch workflow

### Turn workflows on

- Turn on the `kiroAgent.workflows.enabled` setting, then start a new chat ([IDE 1.2 release notes](https://kiro.dev/changelog/ide/1-2/)).
- Use a regular chat. An agent cannot start a workflow in Autopilot, Plan or a spec mode.

With workflows off, an idle chat is not woken. Messages wait for its next turn.

### Install the workflow and its notifier

Install the Kiro CLI's two files at the same paths, as [kiro-cli.md](kiro-cli.md#install-the-workflow-and-its-notifier) shows. That section also says what to change where Haiku 5.5 is not available.

### Allow the grelot commands

When the IDE first asks to run a `grelot` command, allow every `grelot` command. Otherwise each poll waits on approval.

### Start it

When the turn line reads `wake: down, start: start the grelot-watch workflow (~/.kiro/workflows/grelot-watch.workflow.json)`, the agent starts it. It runs as on the Kiro CLI, see [kiro-cli.md, section 3](kiro-cli.md#3-wake-an-idle-chat-with-the-grelot-watch-workflow). To stop a run, use the Workflows area above the chat.

## 4. Chats and names

- **Workflow steps and subagents** do not register and have no name of their own.
- **A rewind** keeps the name. Stop a grelot-watch run started before it, and let the agent start a new one.
- **A new chat** has no name. To go on under an earlier chat's name, the agent runs `grelot register <old name> --paths <path> --desc "<text>" --take-over`. Stop the old chat's run and start a new one.

## 5. Without hooks

Add the line from [the overview](README.md#without-hooks) to a steering file, such as `~/.kiro/steering/grelot.md`.

## 6. Replace the provider file

Copy `kiro-ide.yaml` into the `providers` folder beside your client config, edit it, and run `grelot provider check` on it. See [Provider files](../providers.md).

## 7. Check it

1. In a new chat in a trusted workspace, ask the agent to run `grelot me`.
2. Ask it to register, if it has not, and to start the grelot-watch workflow. The status line reads `wake: watcher`. If every turn says `grelot: not registered` after it registered, the hook file and the `provider:` line name different providers.
3. Let the chat go idle, then post to it from another agent:

   ```sh
   echo "Test message." | grelot post '@<its name>' "Test" --name "no change" --paths "no change" --desc "no change"
   ```

4. The chat wakes at the run's next poll and reads the message with `grelot inbox`.
