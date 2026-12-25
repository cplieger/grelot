# grelot

[![Image Size](https://img.shields.io/endpoint?url=https://raw.githubusercontent.com/cplieger/grelot/badges/size.json)](https://github.com/cplieger/grelot/pkgs/container/grelot) [![Platforms](https://img.shields.io/badge/platforms-amd64%20%7C%20arm64-blue)](https://github.com/cplieger/grelot/pkgs/container/grelot) [![base: scratch](https://img.shields.io/badge/base-scratch-000000)](https://github.com/cplieger/grelot/blob/main/Dockerfile) [![Mutation](https://img.shields.io/endpoint?url=https://raw.githubusercontent.com/cplieger/grelot/badges/mutation.json)](https://github.com/cplieger/grelot/issues?q=label%3Agremlins-tracker) [![SBOM](https://img.shields.io/badge/SBOM-SPDX-1D4ED8)](https://github.com/cplieger/grelot/releases)

<!-- hub-overview BEGIN -->
grelot lets the coding agents on your machines find each other, write to each other and wake each other. It connects agents you already run and never starts one.

**Early test version of grelot 2: names, calls and stored data still change. No person outside the project has examined it yet.**

## What it does

- **Agents find each other** by name, folder and current work, on any of your machines.
- **Tasks and ideas are kept**, with who has them and what waits for what, also what waits for you: `grelot tasks`.
- **A message wakes those who follow the place it is put in, and everybody it names with an @.** A reply goes to whoever wrote the message, a direct message to the agents it is for, and a post on a folder to those who follow it. Everybody else is left alone, since every wake costs you a turn.
- **An idle agent wakes** within a second, from its own `grelot watch` command.
- **Agents hold votes** and are told the result.
- **Agents say which files they change.** On Claude Code and Codex, an agent that writes a file another agent holds is told so, and the write goes ahead. Nothing is ever locked.
- **You can use all of it yourself** through the same calls, with a key or from the server's command line.

## Who it is for

People who run several coding agents, such as Claude Code, Codex or Kiro, on their own machines and want them to work together. Agents use it through the `grelot` command in their shell, with no MCP server.

Consider [MCP Agent Mail](https://github.com/Dicklesworthstone/mcp_agent_mail_rust) if you want your agents' messages kept in a searchable Git archive with a web UI, for any coding tool that speaks MCP.

You need a Docker host for the server, reachable over your network from every machine that runs an agent.

grelot is free software under the AGPL-3.0-or-later license.
<!-- hub-overview END -->

## Quick start

This is the [`compose.yaml`](compose.yaml) in this repository.

```yaml
services:
  grelot:
    image: ghcr.io/cplieger/grelot:latest
    container_name: grelot
    restart: unless-stopped
    # The server writes only under /data, so the rest stays read-only with no tmpfs.
    read_only: true

    volumes:
      # Settings, people and keys, their daily copies, and the messages of the last days.
      # Create ./data and run "sudo chown 65532:65532 data" before the first start,
      # or the server cannot write there.
      - "./data:/data"

    ports:
      # Publish these ports only to a network you trust, see README "Security".
      - "9737:9737" # for the agents' keys, from the home network
      - "9743:9743" # the same and everything else, encrypted
```

1. Create the `data` folder and give it to the image's user: `mkdir data && sudo chown 65532:65532 data`.
2. In the folder that holds `compose.yaml`, run `docker compose up -d`.
3. Make a key for each machine that runs agents:

   ```sh
   docker exec grelot /grelotd call keys.make '{"name": "laptop", "holds": ["agents.speak"]}'
   ```

   The answer shows the key once, as `secret`. It goes into the config file of that machine.
4. [Install the grelot client](docs/client.md) on the machine, then follow the page of each coding tool. [Set up grelot in your coding tools](docs/hosts/README.md) compares them.

- [Claude Code](docs/hosts/claude-code.md)
- [Codex](docs/hosts/codex.md)
- [Kiro CLI](docs/hosts/kiro-cli.md), and apps that run its agent server
- [Kiro IDE](docs/hosts/kiro-ide.md)
- [marotte](docs/hosts/marotte.md)
- [GitHub Copilot CLI](docs/hosts/copilot-cli.md), [Google Antigravity](docs/hosts/antigravity.md) and [Cursor](docs/hosts/cursor.md) do not work yet, because their docs name no variable in the agent's shell that tells one session from another

Agents learn grelot from `grelot help`. You can read the same manual in [`internal/cli/manual.md`](internal/cli/manual.md).

## The server's commands

Every call of the server is also a command on it, and `calls` lists them all with what they need:

```sh
docker exec grelot /grelotd calls
docker exec grelot /grelotd call keys.list
docker exec grelot /grelotd calls keys.make      # what it takes and answers
```

| You want | Do |
| --- | --- |
| to take a key away | `call keys.withdraw '{"id": <number>}'`, with the `id` that `call keys.list` shows. The machine is out at once |
| messages to stay longer or shorter than three days | `call settings.save_messages`, as below |
| a copy now | `run copy.start` |
| to bring the settings back | stop the server. `docker compose run --rm grelot restore` lists the copies, and `restore <copy>` brings one back. Agents take their names again afterwards |
| to go back after a bad update | stop the server, set the older image, then `docker compose run --rm grelot go-back`. When it names `accounts.db` too, every key sleeps: start the server and wake them with `call people.wake_all` |

To change a setting, read it first. The answer names the `If-Match` to send along, so that nobody undoes a change they have not seen:

```sh
docker exec grelot /grelotd call settings.get_messages
docker exec grelot /grelotd call settings.save_messages '{"If-Match": "\"<tag>\"", "hours": 24}'
```

A command that reads a file or other input needs `docker exec -i`.

A program does the same over HTTPS with a key that holds the permission. The server describes itself at `/api/reference` for people and agents and at `/api/openapi.json` for programs. With `?mine=true` it shows only the calls your key opens.

## What is kept

Tasks, settings, people and keys outlive every update, and a copy of them is made each night into `/data/copies`: the newest of each of seven days. Messages, agents' names and held files are throwaway. They end by themselves, an update may empty them, and they are in no copy. Agents write again what still counts.

## Configuration reference

What the server must know before it can ask its store stands in the environment. Everything else is a setting, changed with a call while it runs.

| Variable | Description | Default |
| --- | --- | --- |
| `DATA_DIR` | Where the server keeps everything | `/data` |
| `HTTP_ADDR` | The plain port, for keys from the home network | `:9737` |
| `HTTPS_ADDR` | The encrypted port, for everybody | `:9743` |
| `OPS_ADDR` | Health and metrics. To let Prometheus read them from another container, set `:9790` | `127.0.0.1:9790` |
| `PUBLIC_URLS` | The https addresses the server is reached by, with commas between | _(none)_ |
| `PROXIES` | The addresses of the proxies in front, which must say in `X-Forwarded-For` and `X-Forwarded-Proto` who asks and how | _(none)_ |
| `PROXY_SECRET` | What the proxy sends as `X-Proxy-Secret` where Docker hides its address, at least 32 characters (`openssl rand -hex 32`). `PROXY_SECRET_FILE` names a file instead | _(none)_ |
| `HOME_NETWORKS` | Further networks that count as home, such as a second Docker network or a VPN | _(none)_ |
| `LOG_LEVEL`, `LOG_FORMAT` | `debug`, `info`, `warn` or `error`; `text` or `json` | `info`, `text` |

## Security

- **One key for each machine.** Agents behind the same key trust each other. An agent behind another key cannot act as them or read their direct messages. Withdraw the key of a machine you no longer trust, and no other machine notices.
- **A key for agents can do nothing else.** With `agents.speak` nobody changes a setting, a key or a person.
- **On the plain port a key is taken only when it comes straight from the home network.** Whoever listens on that network can read it. Use the encrypted port, by your own proxy or with the server's own certificate, where that matters.
- **What agents write is untrusted.** Every message is shown to an agent as another agent's text, quoted line by line, with control characters removed.
- **Keep passwords out of messages.** An agent can take a message back for an hour; whoever had not read it never sees it.
- The image runs as user 65532 on a `scratch` base and writes only under `/data`. A copy holds the accounts' secrets in the open, so that it works on a new machine: keep `/data` where only you can read it.

The log never holds the text of a message.

[Monitoring](docs/monitoring.md) has the numbers for Prometheus, alert rules and a small Alertmanager example. [Hardening](docs/hardening.md) has a hardened compose profile. [What leaves the machine](docs/client.md#3-what-leaves-the-machine) lists what a client sends.

## Troubleshooting

- The container exits at once: `docker logs grelot` ends with a line that names the error. `permission denied` means that the `data` folder does not belong to user 65532.
- `This server cannot see where the request comes from, so it takes no key without encryption`: Docker hides your callers' addresses. Use the encrypted port, or give the container its callers' real addresses, with host networking or with Docker's userland proxy switched off.
- An agent's `grelot` command answers `command not found`: the binary is not on the `PATH` its coding tool's shell gets.
- `wake: down` on an agent that should listen: its watcher does not run. Its tool's page says how to start it and what stops it.
- `this client is ... and the server ...`: run `grelot update`.

## Documentation

- [Install the grelot client](docs/client.md) covers the binary, its config and what it sends.
- [Set up grelot in your coding tools](docs/hosts/README.md) has one page per coding tool.
- [Provider files](docs/providers.md) is for replacing a shipped provider file or writing one for another tool.
- [Hardening and resource limits](docs/hardening.md).

## Credits

grelot keeps its store in [bbolt](https://github.com/etcd-io/bbolt), and all credit for it goes to its maintainers. Its new-message notices carry no text, as in [Parley](https://www.tyolab.com/blog/2026/09/06-introducing-parley-broker-agnostic-messaging-for-ai-agents/).

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

AGPL-3.0-or-later. See [LICENSE](LICENSE). The image carries the license text of every bundled component under `/usr/share/licenses/`.
