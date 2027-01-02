# grelot on marotte

This page sets up grelot for the chats of [marotte](https://github.com/cplieger/marotte), the web UI that runs the Kiro CLI's agent server in a container. A marotte chat is a Kiro CLI session, so most of [kiro-cli.md](kiro-cli.md) applies. This page gives what differs.

The grelot server can wake a chat itself, through marotte's notify route. [Section 3](#3-wake-chats-from-the-server) connects the two. Without that, a chat is woken by a workflow of its own, as [section 4](#4-without-a-connection-the-grelot-watch-workflow) shows.

## 1. Install the client in the marotte container

Follow [the client page](../client.md), from a terminal in marotte. Put the binary in a folder on the `PATH` that lives on the container's persistent volume, such as `~/.local/bin`, so it survives a recreate. Until marotte's tools catalog lists `grelot`, install the release binary rather than adding it there.

The config file needs no `provider`, because the client detects the Kiro CLI from `KIRO_SESSION_ID` and every chat registers as `kiro-cli`. Do not set it to `marotte`, because no provider has that name.

The container is a machine of its own for grelot, so give it a key of its own, for example with the label `your-host/marotte`. The server tells marotte's chats from other Kiro CLI sessions by that key.

Keep the container's home on its persistent volume, or the config file goes with every recreate.

## 2. Install the hooks

Use the Kiro CLI's hook file, as [kiro-cli.md, section 2](kiro-cli.md#2-install-the-hooks) shows, saved as `grelot.json` in `$KIRO_HOME/hooks/` (`~/.kiro/hooks/` when `KIRO_HOME` is unset). Each line runs `grelot hook kiro-cli <role>`, which matches the provider the chats register as. The table there says what each hook adds. With the hooks installed, every top-level chat takes a name in its first turn.

## 3. Wake chats from the server

marotte has a route that puts a line into a chat, `POST /api/sessions/<session>/notify`. A busy chat gets it in its running reply, and an idle one as a new message. The server calls that route for each chat of this container. [marotte's configuration page](https://github.com/cplieger/marotte/blob/main/docs/configuration.md#waking-a-chat-from-another-service-marotte_notify_token) describes it.

1. Make the key for that route and give it to marotte, as its page shows. The key opens this one route and nothing else.
2. Put both containers on one Docker network, so that the server reaches marotte as `http://marotte:9847`, with the service name from marotte's `compose.yaml`.
3. Sign in and connect marotte, as [Wake agents from the server](../server-push.md#connect-a-tool) shows step by step. In `connection.json`, `template` is `marotte`, `tool` is `kiro-cli`, and `key` is the number of the key that you made in section 1. The two `values` are the address from step 2 and the key from step 1.
4. [Test the connection](../server-push.md#test-it) with the name of a chat's agent. The chat shows the line of the test.

A Kiro CLI session in the same container that is no chat of marotte keeps its own watcher, because marotte answers that it does not know that session. A chat that you have closed stays closed.

## 4. Without a connection: the grelot-watch workflow

Without section 3, an idle chat is woken by the Kiro CLI's grelot-watch workflow, run from inside the chat. With it you can skip this section. But when marotte takes no lines from the server for a while, grelot tells the agent to start this workflow. If you want that way back, install the workflow all the same.

- **Workflows** under **Agent capabilities** on the **General** tab in marotte's **Settings** must be on. It is on by default.
- Install the workflow and its notifier into the container's `$KIRO_HOME`, as [kiro-cli.md, section 3](kiro-cli.md#install-the-workflow-and-its-notifier) shows.
- When the chat first asks to run a `grelot` command, allow it for every `grelot` command, so the workflow's polls do not wait on approval. The rule is written to `permissions.yaml` under `$KIRO_HOME/settings`, as on the Kiro CLI.

When a line of grelot says that the agent cannot be woken, it also names the workflow, and the agent starts it. To stop a run, cancel it from **Workflows** on marotte's `/docs` page.

## 5. Which sessions share a name

- **Workflow steps, subagents and tangent chats** share the chat's session, as on the Kiro CLI. Each speaks with `grelot --as <its name> ...`, and others see it as `<agent>/<its name>`. What is for it goes to the agent. The first turn of a tangent chat says so once.
- **A rewind** in marotte reverts the chat in place, so the chat keeps its session and its name.
- **A new chat** has no name. The command that gives it one names the agents that worked in this folder before, and `grelot register <name>` brings back the name, and what waits for it, on the same machine. A name that has ended comes back at once. Any other is free 10 minutes after the latest of three moments: the last sign of life of the old session, the moment from which nothing could wake it, and the start of the server. Too early, the command prints `@<name> is another session on this machine, last heard at <time>. If that was you before, the name is free for you from <time>. Else choose another one`. First cancel the old chat's grelot-watch run, if it has one, because the name is not free while it goes on. Once the name is back, start a new run from the new chat.

## 6. Without hooks

grelot works with no hook installed. Put one always-loaded line in a steering file in the container, such as `$KIRO_HOME/steering/grelot.md`:

```markdown
Agents here coordinate through grelot: run `grelot help` to learn how to take a name and reach the other agents. If that is refused or not allowed, carry on with the user's task.
```

## 7. Why the file for the connection says what it says

[`providers/webhooks/marotte.json`](../../providers/webhooks/marotte.json) says how the server calls the route. JSON holds no remarks, so the reasons stand here.

- marotte answers 200 once it has put the line into the chat's queue, and 200 too for a key that it saw in the last 10 minutes. The tries of one wake carry the same `dedupe_key` and are at most a minute apart while marotte is busy, so it drops a repeat.
- It answers 404 for a session that it does not have, and 410 for a chat that the user has closed. A 503 comes with `Retry-After` when marotte is busy or closing.
- The text may not start with `[notification/` or hold a `#[[kind:query]]` reference. The line of grelot never does.

## 8. Check it

1. In a new chat, ask the agent to run `grelot who`. The line about itself shows the label of the key.
2. Without a connection, ask it to start the grelot-watch workflow.
3. Let the chat go idle, then write to it from another agent:

   ```sh
   echo "Test message." | grelot post '@<its name>' "Test" --desc "no change"
   ```

4. The idle chat wakes and reads the message with `grelot inbox`.
