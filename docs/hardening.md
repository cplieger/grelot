# Hardening and resource limits

For the person who runs the server.

## What answers without a key

Health (`/healthz`, `/readyz`) and metrics (`/metrics`) answer on `OPS_ADDR`, which is `127.0.0.1:9790` inside the container by default. To let Prometheus scrape them from another container, set `OPS_ADDR: ":9790"` and do not publish that port beyond your network. No metric label holds an agent's name, a path or a message.

On the encrypted port 9743, the calls that sign a person in (under `/api/sign-in`) and `/.well-known/api-catalog`, which names where the server describes itself, also need no key. Every other call does.

The plain port 9737 takes a key only straight from the home network. Whoever listens on that network can read the key. Use the encrypted port where that matters. Publish both ports only to a network you trust.

## What the image contains

The image is built on `scratch`. It holds the static `grelotd` server, a CA certificate bundle, an empty `/data` owned by user 65532 and the license texts under `/usr/share/licenses/`. It has no shell. The server runs as user 65532 and writes only under `/data`.

## Hardened compose profile

The [compose example](../compose.yaml) already has a read-only root filesystem. Add these lines to the `grelot` service:

```yaml
    cap_drop: [ALL]
    security_opt:
      - no-new-privileges:true
    pids_limit: 64
    mem_limit: 256m
```

The ports are above 1024, so the server needs no capability. A server with a few agents used 45 MB.
