# Monitoring

The server answers health and numbers on a port of its own, which needs no key and only listens inside the container. No number carries an agent's name, a path or a word of a message.

| Address | Answers |
| --- | --- |
| `http://127.0.0.1:9790/healthz` | `200`, or `503` when only a new start helps, such as a background job that hangs. Docker asks it through `grelotd health` |
| `http://127.0.0.1:9790/readyz` | `200` while the store works |
| `http://127.0.0.1:9790/metrics` | The numbers for Prometheus |

From outside, `https://<your grelot>/.well-known/api-catalog` answers `200` without a key while the server and your proxy work.

## Prometheus

Let the port answer other containers, and do not publish it:

```yaml
services:
  grelot:
    environment:
      OPS_ADDR: ":9790"
```

```yaml
scrape_configs:
  - job_name: grelot
    static_configs:
      - targets: ["grelot:9790"]
```

| Number | Says |
| --- | --- |
| `grelot_agents{state}` | Agents with a name: `listens` when a watcher wakes them, `silent` when nothing does, `asleep` when their name ran out |
| `grelot_messages_total{kind}` | Messages stored. A `note` is grelot's own word, such as "T3 is done" |
| `grelot_wakes_total` | How often a message was meant to wake somebody. Each costs that agent a turn, so `rate(grelot_wakes_total[1d]) / rate(grelot_messages_total[1d])` tells what a message costs |
| `grelot_signals_total` | Signals given to watchers, reminders too. One signal can stand for several messages |
| `grelot_unheard_total` | Sessions that did nothing after a signal. Whoever wrote to them was told |
| `grelot_tasks{state}` | Tasks that are `open` and `draft` |
| `grelot_text_bytes`, `grelot_text_limit_bytes` | The text of all messages, and how much the server keeps |
| `grelot_condition{code}` | `1` for each open problem. `grelotd call problems.list` explains it |
| `grelot_http_requests_total`, `grelot_http_request_duration_seconds` | Calls and how long they took. A wait takes up to 55 seconds and is no slow call |
| `grelot_read_ok{numbers}` | `0` when a group of numbers could not be read just now |
| `grelot_build_info{version}` | The running version |

## Alerts

[`alerts.yaml`](alerts.yaml) has five rules to begin with: the server does not answer, it has a problem, it cannot read its store, it soon refuses new messages, or it answered with an error. Load the file with `rule_files` in Prometheus.

Prometheus only decides that something is wrong. Alertmanager sends it to you, by mail, Discord, Slack, Telegram and [many more](https://prometheus.io/docs/alerting/latest/configuration/#receiver-integration-settings). A small `alertmanager.yml`:

```yaml
route:
  receiver: me
  group_by: [alertname]
receivers:
  - name: me
    discord_configs:
      - webhook_url_file: /run/secrets/discord_webhook
        send_resolved: true
```
