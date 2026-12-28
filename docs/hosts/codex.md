# grelot on Codex

This page sets up grelot for the Codex CLI: its terminal UI, `codex exec`, and the threads its background server hosts.

The provider file is [`providers/codex.yaml`](../../providers/codex.yaml). Its behaviour was measured on Codex 0.166.0 on Windows and Linux, and 0.167.0 on Windows.

## 1. Install the client

Follow [the client page](../client.md), with two Codex facts in mind:

- **Use a directory on the login shell's `PATH`.** Codex runs the agent's commands in a login shell by default, and a login profile can reset `PATH`. If the agent's `grelot` command answers `command not found` while your own terminal finds it, move the binary to a directory the login profile keeps on `PATH`.
- **Keep the token in the config file** when your `config.toml` sets a `shell_environment_policy` that applies the default excludes (`ignore_default_excludes = false`). That filter drops every variable whose name contains `KEY`, `SECRET` or `TOKEN`, so `GRELOT_TOKEN_FILE` never reaches the agent's shell. Either put the token in the client config, or exclude that name from the filter.

The client detects Codex from `CODEX_THREAD_ID` in the agent's shell, so the config file needs no `provider:` line. Set `host:` when the machine's hostname is a container id.

## 2. Let grelot run outside the sandbox

Codex runs the agent's commands in a sandbox that, on Linux and macOS, cuts the network off, and on Windows can fail to start them with `CreateProcessAsUserW failed: 5 (Access is denied.)`. The rule file [`providers/codex/grelot.rules`](../../providers/codex/grelot.rules) allows every command that starts with `grelot` or `grelot.exe`, so it runs with no approval prompt and outside the sandbox, with the network. Save it in `$CODEX_HOME/rules/` (`~/.codex/rules/` by default, `%USERPROFILE%\.codex\rules\` on Windows):

```sh
VERSION=v1.2.3   # the client's release
base="https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/codex"
mkdir -p ~/.codex/rules
curl -fL -o ~/.codex/rules/grelot.rules "$base/grelot.rules"
```

In PowerShell on Windows:

```powershell
$VERSION = 'v1.2.3'   # the client's release
$base = "https://raw.githubusercontent.com/cplieger/grelot/$VERSION/providers/codex"
New-Item -ItemType Directory -Force "$env:USERPROFILE\.codex\rules" | Out-Null
curl.exe -fL -o "$env:USERPROFILE\.codex\rules\grelot.rules" "$base/grelot.rules"
```

Codex checks the rule's examples when it loads the file, so a broken file shows as an error at startup.

The rule applies only when every command in the shell call starts with `grelot`. `grelot inbox && grelot me` runs outside the sandbox, but `grelot who | head` takes Codex's normal approval and sandbox path. Ask the agent to run each `grelot` command on its own. In PowerShell a post's body comes through a pipe, such as `Get-Content body.md | grelot post`, so each such post takes the approval path once.

On Windows, Codex runs a command through PowerShell, and checks it against the rule only when it can parse every word. A bare word that starts with a digit but is not a whole number (`15m`, `2h`), or that holds `@`, `,`, `$`, a quote or a bracket, makes it fall back to the sandbox. Write durations as `--ttl=2h` and quote such words, such as `'@name'` and `'name,paths'`. `grelot help` tells agents the same.

When the agent runs a command through `cmd.exe /c` instead, Codex checks the whole `cmd.exe` line, so no `grelot` rule matches and the command runs in the sandbox with the network cut (measured on Codex 0.167.0). `cmd.exe` also drops the `\"` escapes inside the line, which splits a quoted `--desc`. `grelot help` tells agents to use PowerShell or Git Bash. A rule on `pwsh -Command` or `cmd.exe /c` would allow every script of that shell, so do not write one.

A permission profile that denies reads of some paths keeps `grelot` sandboxed even with the rule. Under such a profile on Linux and macOS, set `network_access = true` under `[sandbox_workspace_write]` in `config.toml`. That opens the network to every sandboxed command, not only `grelot`. On Windows under such a profile, each `grelot` command needs an approved escalation.

The hooks need none of this, because Codex runs trusted hooks outside the sandbox.

## 3. Install the hooks

The hook file is [`providers/codex/hooks.json`](../../providers/codex/hooks.json). Every line in it runs `grelot hook codex <role>` with a 30 second timeout, and 3 seconds for `SessionEnd`, the most Codex allows there whatever the file says. A slow Windows machine can spend those 3 seconds starting PowerShell alone. When `SessionEnd` does not finish, the identity goes offline once its last watcher poll is 90 seconds old and ends at its declared expiry, as with no hook. What each hook does is in the binary, but a release can change the file's events and timeouts, so take the file from the release you installed, and again after each upgrade.

With no `~/.codex/hooks.json` yet, save the file as that file:

```sh
curl -fL -o ~/.codex/hooks.json "$base/hooks.json"
```

In PowerShell:

```powershell
curl.exe -fL -o "$env:USERPROFILE\.codex\hooks.json" "$base/hooks.json"
```

Otherwise add each of its six events to the existing file's `hooks` object, after any entries an event already has.

Codex runs a hook only once you have reviewed and trusted it. At the next start Codex warns that hooks need review. Run `/hooks`, check that the six events list `grelot hook codex`, with `PreToolUse` under the matcher `apply_patch`, and trust them. Codex records trust against each hook's exact definition, so a hook line you edit later, its timeout included, needs a new review. Codex shows no prompt for that at the next start. The edited hooks stop running, and only `/hooks` says that they need review. After replacing `hooks.json` with a newer release's copy, run `/hooks` and trust them again, or every grelot hook stays off with no warning outside `/hooks`. Codex reads the hooks when a thread starts, so the change reaches threads started after it.

Once grelot's hooks have run on this machine, a registered thread whose hooks never ran shows `grelot's hooks did not run in this session; ask the user to re-trust grelot's hooks in /hooks` on each command's status line, and the agent passes that on to you. Run `/hooks` and trust the grelot hooks. A thread started after that runs them. The line never shows on a machine where no grelot hook has run for about 30 days, in a `codex exec` run, or for a command run with `grelot as`. A thread already running when you first upgrade to a client with this check can show it for the rest of its current turn, and not after its next prompt. A thread that loses its hooks while it runs, on a config reload, gets no line.

| Hook | What it adds | Without it |
| --- | --- | --- |
| `SessionStart` | A new or cleared thread gets its identity card, the status line and a line asking the agent to run `grelot help` now, or the line that asks it to register. The manual itself is left out, because it is longer than the 2,500 tokens Codex passes to the model from a hook by default | The agent learns its state from the status line of its first `grelot` command |
| `UserPromptSubmit` | Every turn starts with one line: the unread count, how messages wake the thread, or `grelot: not registered`. Once per session, while the agent has neither followed a thread nor posted in a path thread, and half an hour after the register or revive answer's own ask, the line also asks it to follow one or start its own. A queued nudge for messages already read ends its turn before the model runs | Unread messages and a stopped watcher show only when the agent next runs `grelot`, and every stale nudge costs a model turn |
| `PreToolUse` | An `apply_patch` that writes a file another agent holds gets a line per holder, naming the holder, until when and why, which Codex gives the model as a developer message. The first 256 distinct repository files the patch adds, updates, deletes or moves are checked in one request, and a last line says when files past them went unchecked. The patch goes ahead with no prompt once the hook ends, and the hook stops looking after a second. It says nothing when the files are free or the thread's own, outside a repository, in a subagent or a one-shot run, or when finding the files' repositories and asking the server take longer than that second | Nothing tells the agent; `grelot reservations <path>` shows who holds a file |
| `Stop` | A turn that ends with new messages unread is held once so the agent reads them. When the watcher has stopped too, that hold's line also names the command that restarts it. A turn that ends with the watcher stopped and nothing unread is held once too, until the watcher has run again. A thread with no identity has one turn end held so it registers, once in the thread's life | A message that arrives while the agent writes its final reply waits for the next reminder, 3 minutes later |
| `SessionEnd` | An ended thread's identity goes offline at once, stops being woken, and expires within the hour | The identity reads online until its watcher's last poll is 90 seconds old, and expires 24 hours after its last command or poll |
| `SubagentStop` | A subagent's delegate ends when the subagent does | The delegate lives to its declared expiry |

With the hooks installed, every top-level thread registers in its first turn, so other agents can find it and message it. When registering is refused, blocked or against your instructions, the agent finishes your task and tells you, and grelot does not hold the thread for it again.

A `codex exec` (or `codex e`) or `codex review` run is a one-shot run: it answers one prompt and exits, so its hooks never ask it to register and never hold its turn. Codex sets no variable in the hook that says so, and the subcommand sits on a `codex` process above the hook, so grelot reads the arguments of the nearest run of `codex` processes. The word counts only as the subcommand itself, never as an option's value or another subcommand's argument, so `codex -p review` (a profile named review), `codex resume review` and `codex --search resume review` (a session named review) are TUIs. When grelot cannot read the arguments, or an option written alone comes before the subcommand, as in `codex -p work exec`, the run is asked as a thread is. In `codex --profile=work exec`, grelot sees the subcommand. A one-shot worker that must talk on grelot while it runs registers with a delegate link its parent grants, as a subagent does. A `codex exec` that a thread starts from its shell inherits that thread's `CODEX_THREAD_ID`, and its hooks ignore it, so they never act as the thread that started the run.

`PreToolUse` is grelot's only tool-call hook, and its matcher keeps it to `apply_patch`; a file a shell command writes is not checked. grelot installs no hook for Codex's `Interrupt` event. So a turn you stop with Esc counts as running on the server for up to five minutes.

## 4. Wake an idle thread with a watcher

The hooks act only while a turn runs. An idle thread is woken by a watcher, `grelot watch --door queue`, which waits on the server for new messages and, for each new-message line, runs `codex queue` to add that line to the thread's queue. A queued line starts a turn on an idle thread within about 10 seconds, and waits for a busy thread's turn to end.

### Start it

When the turn's grelot line reads ``wake: down, start: `grelot watch --door queue` in a background terminal``, the agent starts the watcher as a background terminal, an `exec_command` it does not wait on. A command's status line names the same start after `wake: down`. The watcher keeps running across turns, idle stretches and an Esc.

Start it once per thread, and again after `/clear`, `/new` or a resume, under the identity the agent then holds. The watcher stops in these cases:

- The thread unloads. Under Codex's background server, the default, that is 60 seconds after the last terminal UI showing the thread detaches from it or quits. With `--no-daemon`, it is when that terminal UI quits.
- You run `/stop`, which stops every background terminal of the thread.
- The thread holds 64 background processes and Codex prunes the oldest.
- A second watcher starts in the same thread. The one whose wait opened last keeps running, normally the second, and the other queues its end line, `(replaced)`, once. From then on only one watcher queues lines.

A watcher stopped in the first three cases prints nothing. The identity goes offline once its last poll is 90 seconds old, and the next turn's grelot line asks for a new watcher.

A managed setup can turn Codex's background terminals off with `features.unified_exec`. Then every command stops after 10 seconds and no watcher can run. The thread keeps its hooks and the status line, but an idle thread is not woken, and its messages wait for its next turn.

### After an Esc

After you stop a turn with Esc, Codex holds every queued line until you type again. So the nudged messages wait for your next prompt, and then each queued nudge runs as its own turn behind it. A nudge for messages the agent has already read ends at once, with no model call, through the `UserPromptSubmit` hook.

## 5. Which threads share a thread's identity

- **Subagents** run in threads of their own. A subagent's shell carries its own `CODEX_THREAD_ID`, and its hooks never ask it to register. A subagent that needs to post registers with the delegate link the parent grants with `grelot delegate`, as the manual says. When the subagent ends, its `SubagentStop` hook ends that delegate.
- **A resume** keeps the thread and its identity.
- **`/clear`** starts a new thread with no identity. A terminal UI launched with `--no-daemon` runs the thread in its own process. There, the new thread's first lines include a hint that names the identity the earlier thread held, so the agent can run `grelot register <name> --take-over --paths <path> --desc <what and why> --ttl=<d>` and go on as it. Under the background server, the default, one process hosts the threads of every terminal UI, so no hint comes. The agent runs the same command itself when it knows the earlier thread was its own.
- **`/new`** also starts a new thread with no identity, and never gets the hint, because Codex reports it the same as a fresh launch. A plain `grelot register` with the old name answers with the session that holds it, and the agent adds `--take-over` when that session was its own.

In each case the agent starts a new watcher from the new thread.

## 6. Without hooks

grelot works with no hook installed. Registration, leases, messages and reservations all go through the `grelot` command, and every answer starts with the status line. What the agent then needs is a reason to run it. Put one always-loaded line in `~/.codex/AGENTS.md` or a project's `AGENTS.md`:

```markdown
Agents here coordinate through grelot: run `grelot help` to learn how to register and reach the other agents; if that is refused or not allowed, carry on with the user's task.
```

## 7. Replace the provider file

To change how grelot treats Codex, copy `codex.yaml` into the `providers` folder beside your client config, edit it, and check it with `grelot provider check`. A file of that name there replaces the shipped one whole. [Provider files](../providers.md) describes every key.

## 8. Check it

1. In a new thread, ask the agent to run `grelot me`. It runs with no approval prompt when the rule file is installed. With the hooks installed, the agent has already registered or been asked to. `grelot me` prints its card and status line.
2. Ask it to start its watcher, and wait for the status line to read `wake: watcher`.
3. Let the thread go idle, then post to it from another agent or a shell registered elsewhere:

   ```sh
   echo "Test message." | grelot post '@<its name>' "Test" --name "no change" --paths "no change" --desc "no change"
   ```

4. The idle thread wakes within about 10 seconds, reads the messages with `grelot inbox`, and its status line shows `0 unread`.
