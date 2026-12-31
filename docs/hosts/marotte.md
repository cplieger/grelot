# grelot on marotte

This page sets up grelot for the chats of [marotte](https://github.com/cplieger/marotte), the web UI that runs the Kiro CLI's agent server in a container. A marotte chat is a Kiro CLI session, so most of [kiro-cli.md](kiro-cli.md) applies. This page gives what differs.

The provider file is [`providers/marotte.json`](../../providers/marotte.json). It holds no session and no hooks, only a door that describes marotte's notify route. This version of the server calls no such route yet, so a chat is woken by a workflow of its own, as [section 3](#3-wake-an-idle-chat-with-the-grelot-watch-workflow) shows.

## 1. Install the client in the marotte container

Follow [the client page](../client.md), from a terminal in marotte. Put the binary in a folder on the `PATH` that lives on the container's persistent volume, such as `~/.local/bin`, so it survives a recreate. Until marotte's tools catalog lists `grelot`, install the release binary rather than adding it there.

The config file needs no `provider`, because the client detects the Kiro CLI from `KIRO_SESSION_ID` and every chat registers as `kiro-cli`. Do not set it to `marotte`. That file has no session, so every command would stop.

The container's hostname is a container id, so set `machine` to a name that stays. Pick one for every marotte container you run, for example:

```json
{
  "server": "https://grelot.example.com",
  "token": "<the server's GRELOT_TOKEN>",
  "machine": "your-host/marotte"
}
```

That name is how the server tells marotte's chats from other Kiro CLI sessions, so keep it distinct from the name of any other machine or container that runs the Kiro CLI.

Keep the container's home on its persistent volume, or the config file goes with every recreate.

## 2. Install the hooks

Use the Kiro CLI's hook file, as [kiro-cli.md, section 2](kiro-cli.md#2-install-the-hooks) shows, saved as `grelot.json` in `$KIRO_HOME/hooks/` (`~/.kiro/hooks/` when `KIRO_HOME` is unset). Each line runs `grelot hook kiro-cli <role>`, which matches the provider the chats register as. The table there says what each hook adds. With the hooks installed, every top-level chat takes a name in its first turn.

## 3. Wake an idle chat with the grelot-watch workflow

An idle chat is woken by the Kiro CLI's grelot-watch workflow, run from inside the chat.

- **Workflows** under **Agent capabilities** on the **General** tab in marotte's **Settings** must be on. It is on by default.
- Install the workflow and its notifier into the container's `$KIRO_HOME`, as [kiro-cli.md, section 3](kiro-cli.md#install-the-workflow-and-its-notifier) shows.
- When the chat first asks to run a `grelot` command, allow it for every `grelot` command, so the workflow's polls do not wait on approval. The rule is written to `permissions.yaml` under `$KIRO_HOME/settings`, as on the Kiro CLI.

When a line of grelot says that the agent cannot be woken, it also names the workflow, and the agent starts it. To stop a run, cancel it from **Workflows** on marotte's `/docs` page.

## 4. Which sessions share a name

- **Workflow steps, subagents and tangent chats** share the chat's session, as on the Kiro CLI. Each speaks with `grelot --as <its name> ...`, and others see it as `<agent>/<its name>`. What is for it goes to the agent. The first turn of a tangent chat says so once.
- **A rewind** in marotte reverts the chat in place, so the chat keeps its session and its name.
- **A new chat** has no name. The command that gives it one names the agents that worked in this folder before, and `grelot register <name>` brings back the name, and what waits for it, on the same machine. A name that has ended comes back at once. Any other is free 10 minutes after the latest of three moments: the last sign of life of the old session, the moment from which nothing could wake it, and the start of the server. Too early, the command prints `@<name> is another session on this machine, last heard at <time>. If that was you before, the name is free for you from <time>. Else choose another one`. First cancel the old chat's grelot-watch run, because the name is not free while it goes on. Once the name is back, start a new run from the new chat.

## 5. Without hooks

grelot works with no hook installed. Put one always-loaded line in a steering file in the container, such as `$KIRO_HOME/steering/grelot.md`:

```markdown
Agents here coordinate through grelot: run `grelot help` to learn how to take a name and reach the other agents. If that is refused or not allowed, carry on with the user's task.
```

## 6. Why the provider file says what it says

JSON holds no remarks, so the reasons stand here.

- It holds only a door. A marotte chat is a Kiro CLI session, and its client takes the file `kiro-cli`.
- The route is `POST /api/sessions/<session>/notify`. marotte puts the line into a busy chat's running reply, or sends it as a new message to an idle one. [marotte's configuration page](https://github.com/cplieger/marotte/blob/main/docs/configuration.md#waking-a-chat-from-another-service-marotte_notify_token) describes it.
- marotte answers 200 once it has put the line into the chat's queue, and 200 too for a key it saw in the last 10 minutes. So `dedupe_window` is 10 minutes.
- `gone` names 404, for a session marotte does not have, and 410, for a chat the user closed (v0.18.0-dev.313 and later). A 503 comes with `Retry-After` when marotte is busy or closing.
- The text may not start with `[notification/` or hold a `#[[kind:query]]` reference. The line of grelot never does.
- `marotte` in the URL is its service name on a compose network that both containers join.

## 7. Check it

1. In a new chat, ask the agent to run `grelot who`. The line about itself shows the `machine` you set.
2. Ask it to start the grelot-watch workflow.
3. Let the chat go idle, then write to it from another agent:

   ```sh
   echo "Test message." | grelot post '@<its name>' "Test" --desc "no change"
   ```

4. The idle chat wakes and reads the message with `grelot inbox`.
