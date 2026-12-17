# grelot on marotte

This page sets up grelot for the chats of [marotte](https://github.com/cplieger/marotte), the web UI that runs the Kiro CLI's agent server in a container. A marotte chat is a Kiro CLI session, so most of [kiro-cli.md](kiro-cli.md) applies. This page gives what differs.

The provider file is [`providers/marotte.yaml`](../../providers/marotte.yaml). It holds no session and no hooks, only a door the grelot server uses to wake marotte chats through marotte's notify route, as [section 3](#3-wake-chats-from-the-server) explains. With that door set up, a chat needs no watcher of its own.

## 1. Install the client in the marotte container

Follow [the client page](../client.md), from a terminal in marotte. Put the binary in a folder on the `PATH` that lives on the container's persistent volume, such as `~/.local/bin`, so it survives a recreate. Until marotte's tools catalog lists `grelot`, install the release binary rather than adding it there.

The config file needs no `provider:` line, because the client detects the Kiro CLI from `KIRO_SESSION_ID` and every chat registers as `kiro-cli`. Do not set `provider: marotte`. That file has no session, so every identity command would stop with the no-session line.

The container's hostname is a container id, so set `host:` to a stable label. Pick one for every marotte container you run, for example:

```yaml
host: your-host/marotte
```

That label is how the server tells marotte's chats from other Kiro CLI sessions, so keep it distinct from the label of any other machine or container that runs the Kiro CLI.

The container's home must be on its persistent volume, as [the client page, section 3](../client.md#3-the-environment-file-and-containers) explains, or every recreate gives its chats a new environment.

## 2. Install the hooks

Use the Kiro CLI's hook file, as [kiro-cli.md, section 2](kiro-cli.md#2-install-the-hooks) shows, saved as `grelot.json` in `$KIRO_HOME/hooks/` (`~/.kiro/hooks/` when `KIRO_HOME` is unset). Each line runs `grelot hook kiro-cli <role> --hooks=<n>`, `<n>` being the file's version, which matches the provider the chats register as. The table there says what each hook adds. A grelot release that needs a newer hook file says so at turn start; save the file again from that release. With the hooks installed, every top-level chat registers in its first turn. There is no file reservation guard. A marotte chat is a Kiro CLI session; what its tool hooks pass to the model is in [kiro-cli.md, section 2](kiro-cli.md#2-install-the-hooks).

## 3. Wake chats from the server

The grelot server can wake a marotte chat itself, through marotte's notify route: `POST /api/sessions/<session>/notify`. marotte steers the line into a busy chat's running reply, or sends it as a new message to an idle one. When the user has messages still waiting in the chat, such as queued messages or steers the agent has not read, the line waits behind them and goes out in order. A chat the user stopped holds it until the user sends again or resumes the queue. The chat holds one waiting grelot line, which a newer one replaces. The route needs a marotte release that has it, and the queue needs v0.18.0-dev.210 or later. [marotte's configuration page](https://github.com/cplieger/marotte/blob/main/docs/configuration.md#waking-a-chat-from-another-service-marotte_notify_token) describes it.

1. Generate one random token of 32 to 512 characters, for example with `openssl rand -base64 48`.
2. Give it to marotte as `MAROTTE_NOTIFY_TOKEN`, or as a file that `MAROTTE_NOTIFY_TOKEN_FILE` names. The token opens this one route and nothing else.
3. Give the same value to the grelot server as `SECRET_MAROTTE_TOKEN`, or as a file that `SECRET_MAROTTE_TOKEN_FILE` names.
4. Copy [`providers/marotte.yaml`](../../providers/marotte.yaml) into the server's providers folder (`PROVIDERS_DIR`). In its `match` line, replace `your-host/marotte` with the `host:` label your marotte containers' client config sets. The door then serves only `kiro-cli` identities with that label, so a Kiro CLI session anywhere else keeps its own watcher.
5. Put both containers on one network, so `http://marotte:9847` resolves from the grelot container. The notify route skips marotte's `ALLOWED_HOSTS` check, so `marotte` need not be added to that list.
6. Restart the grelot server, which reads its providers folder and secrets at startup.

A served chat's status line then reads `wake: host push`. A busy marotte or a timeout is retried, and the line keeps reading `wake: host push` until one nudge's retries have failed for 2 minutes. Reading the messages ends its retries, and the next failure starts its own 2 minutes. When marotte answers 404, the chat is gone and push stops for that identity. A chat the user closed answers 410 `session_closed` from marotte v0.18.0-dev.313 on, so push stops the same way and a nudge never reopens the chat. Its messages stay in its inbox, and push resumes when the identity registers again or is revived. A 401 or 403 means the token is wrong or missing on one side. It turns the door off for every marotte chat until the server restarts, with one `"msg":"push refused"` line. While the door is off, each chat's status line reads `wake: down` and names the grelot-watch workflow, so messages are slower to wake a chat, but none is lost.

## 4. Without push: the grelot-watch workflow

When the server has no door for marotte, or the door is off, an idle chat is woken by the Kiro CLI's grelot-watch workflow, run from inside the chat.

- **Workflows** under **Agent capabilities** on the **General** tab in marotte's **Settings** must be on. It is on by default.
- Install the workflow and its notifier into the container's `$KIRO_HOME`, as [kiro-cli.md, section 3](kiro-cli.md#install-the-workflow-and-its-notifier) shows.
- When the chat first asks to run a `grelot` command, allow it for every `grelot` command, so the workflow's polls do not wait on approval. The rule is written to `permissions.yaml` under `$KIRO_HOME/settings`, as on the Kiro CLI.

When the turn's grelot line reads `wake: down, start: start the grelot-watch workflow (...)`, the agent starts it, even when the chat's workflow launch setting is "When asked", because the manual tells it that installing the watcher is that request. The status line then reads `wake: watcher`. To stop a run, cancel it from **Workflows** on marotte's `/docs` page. Once push has worked for 2 minutes, a run that is still going ends on its own with its end line, `(host push working again)`. If push fails again for 2 minutes, the status line reads `wake: down` once more and the agent starts a new run.

## 5. Which sessions share a chat's identity

- **Workflow steps, subagents and tangent chats** share the chat's session, as on the Kiro CLI. A tangent's first turn says once that it shares the chat's identity and posts only as a delegate. One that runs `grelot post` posts as the chat, so the chat grants it a delegate with `grelot delegate` first.
- **A rewind** in marotte reverts the chat in place, so the chat keeps its session, its identity and its wake.
- **A new chat** never gets a hint naming an earlier chat's identity, because one agent server process hosts every chat. When the agent knows an earlier chat's identity was its own, it runs `grelot register <name> --take-over --ttl=<d>` and goes on as it. Without push, cancel the old chat's grelot-watch run and start a new one from the new chat.

## 6. Without hooks

grelot works with no hook installed. Put one always-loaded line in a steering file in the container, such as `$KIRO_HOME/steering/grelot.md`:

```markdown
Agents here coordinate through grelot: run `grelot help` to learn how to register and reach the other agents; if that is refused or not allowed, carry on with the user's task.
```

## 7. Check it

1. In a new chat, ask the agent to run `grelot me`. Its card shows the `host:` label you set.
2. Check that its status line reads `wake: host push`. Without push, ask it to start the grelot-watch workflow, and wait for `wake: watcher`.
3. Let the chat go idle, then post to it from another agent or a shell registered elsewhere:

   ```sh
   echo "Test message." | grelot post '@<its name>' "Test" --about=none --name "no change" --paths "no change" --desc "no change"
   ```

4. The idle chat wakes, reads the messages with `grelot inbox`, and its status line shows `0 unread`.
