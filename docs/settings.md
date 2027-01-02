# Settings

This page is for whoever runs the grelot server. It lists what you can set and shows how to do it. The settings lie in the store of the server, and a change counts at once.

## How to set something

Each section has an address below `/api/settings/`. Read it first, because a save needs its `tag`. Then send the whole section back with the values that you want. The key of a machine is enough for most settings. Write it into a file that only you can read, `key.txt`, as `Authorization: Bearer <the key of this machine>`. In the command itself every program on the machine could read it.

```sh
url=https://grelot.example.com:29250
curl -s --cacert grelot.crt -H @key.txt $url/api/settings/general
curl -s --cacert grelot.crt -H @key.txt -X PUT -H 'If-Match: "<tag>"' -H 'Content-Type: application/json' \
  -d '{"value": {"time_zone": "Europe/Paris"}}' $url/api/settings/general
```

`grelot.crt` is the certificate of the server, as in [Trust the certificate of the server](client.md#trust-the-certificate-of-the-server). Leave the option out on a machine that trusts it.

`POST /api/settings/keeping/check` with the same body says what a save would refuse, and how many things it ends and how old the oldest is. It changes nothing. The [API reference](api-reference.md) has every call.

## Sign in from a terminal

Some things need you, and no key does them. A call that needs you answers a key with `person_required`. In an empty folder, run `umask 077`. Put `grelot.crt`, the certificate of the server, into it, write `me.json` with your `username` and `password`, and sign in:

```sh
url=https://grelot.example.com:29250
ask() { curl -s --cacert grelot.crt -b cookies -c cookies -H 'Sec-Fetch-Site: same-origin' -H 'Content-Type: application/json' "$@"; }
ask -d @me.json $url/api/auth/login/password
ask -d @code.json $url/api/auth/login/code
me=$(ask -o /dev/null -D - $url/api/auth/me | tr -d '\r' | sed -n 's/^[Aa]ccount-[Hh]int: //p')
```

Before the second call, write the `pending.ticket` that the first one answers and the code of your authenticator app into `code.json`: `{"ticket": "<ticket>", "code": "<code>"}`.

Every call that changes something then names your account:

```sh
ask -H "Account-Expect: $me" -X PUT -H 'If-Match: "<tag>"' -d '{"value": {"hour": 4, "nightly": 14, "by_hand": 7, "by_key": 3}}' $url/api/settings/backups
```

`$me` is a mark of your account and no secret. A sign-in ends when you have not used it for half an hour. A call that answers `auth_recent_auth_required` wants one that is less than 10 minutes old, so sign in again. Delete `me.json`, `code.json`, `key.txt` and `cookies` when you are done.

## How long things stay

These are in the section `keeping`. A shorter time deletes what is older. After such a save nothing that is there ends for one day, so you can put a mistake right.

| Field | What it means | At first | From, to |
| --- | --- | --- | --- |
| `message_days` | a message, after the last word in it | 3 | 1 to 365 |
| `everyone_days` | a message to everybody | 7 | 1 to 365 |
| `work_days` | finished work, after the last word in it or after somebody opened it | 14 | 1 to 365 |
| `record_days` | the line that is left of finished work, and questions to you with your words | 365 | 30 to 3650, or `null` for ever |
| `version_days` | older versions of documents and work. What you wrote stays | 30 | 1 to 365 |
| `name_hours` | the name of an agent that nothing can wake | 24 | 2 to 720 |
| `name_waits_days` | a name that has ended, until its agent can no longer come back to it | 3 | 1 to 30 |

The key of a machine can make these longer. Only you can make them shorter, because that deletes something.

## The other sections

| Section | Field | What it means | At first |
| --- | --- | --- | --- |
| `general` | `time_zone` | the time zone in which a day is counted, such as `Europe/Paris`. The nightly backup goes by it too. While it is empty, the time zone of the container counts, which `TZ` sets | empty, which is `UTC` without a `TZ` |
| `backups` | `hour` | the hour of the nightly backup | 2 |
| `backups` | `nightly`, `by_hand`, `by_key` | how many backups of each kind stay. With fewer than before, the next backup removes the older ones. With 0 no more are made, and the ones that are there stay until you delete them | 7, 7, 3 |
| `store` | `max_mb` | how large the store may become. From 80 percent on the server warns, and from 90 percent on it takes nothing new | 2048. `null` is no limit |
| `paths` | `root` | the path in which all repositories lie, as every agent names it. You can change it while no path is stored | `/workspace` |
| `log` | `level` | `debug`, `info`, `warn` or `error` | `info` |

Only you can change the section `backups`, with a sign-in that is less than 10 minutes old.

## How the server is reached

`/api/signin/reach` says which proxies the server trusts, which certificate it uses and which names your monitoring may call it by. Only you can change it, with a sign-in that is less than 10 minutes old. A save counts at once, on all ports.

| Field | What it means |
| --- | --- |
| `trusted_proxies` | the address of each reverse proxy in front of the server, such as `192.0.2.5`. The server then takes the address of a visitor from the proxy. `192.0.2.0/24` trusts a whole network, and every device in it can claim to be somebody else |
| `certificate_path`, `key_path` | the two files of a certificate that another program renews, as the container sees them. The server takes new files by itself. While both are empty it uses its own certificate |
| `monitoring_names` | the names by which Prometheus may ask on port 29251. An address in numbers needs no entry |

Everything is empty at first. Send all four fields with each save:

```sh
ask $url/api/signin/reach
ask -H "Account-Expect: $me" -X PUT -H 'If-Match: "<tag>"' \
  -d '{"value": {"trusted_proxies": [], "certificate_path": "", "key_path": "", "monitoring_names": ["grelot"]}}' $url/api/signin/reach
```

### Put a reverse proxy in front

A proxy with a certificate that your machines already trust saves you the step with the server's own certificate. Send its calls to port 29252 of the server.

1. Give the server the address that your machines will use, and the address of the proxy as the server sees it. This needs no sign-in. The command warns you when others than the proxy come from that address too.

   ```sh
   docker exec grelot /grelotd admin set-address https://grelot.example.com --proxy 192.0.2.5
   ```

2. See that the proxy passes on `Host`, and sends the address of the visitor in `X-Forwarded-For` and one single `X-Forwarded-Proto: https`. It has to replace what a visitor sends in that header. Without it the server takes every call for one without encryption, and answers each agent with `auth_https_required`.

| Proxy | What to write |
| --- | --- |
| Caddy | `reverse_proxy grelot:29252`. It sends all three by itself ([its guide](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy#defaults)) |
| nginx | the lines below, in the `server` block that has your certificate ([its guide](https://nginx.org/en/docs/http/ngx_http_proxy_module.html#proxy_set_header)) |
| Traefik | a router and a service for `http://grelot:29252`, in [a file](https://doc.traefik.io/traefik/reference/install-configuration/providers/others/file/). Do not use labels on the container: Traefik sends nobody to [a container that is unhealthy](https://github.com/traefik/traefik/blob/master/pkg/provider/docker/config.go), so your agents could not reach grelot then. It sends all three by itself ([its guide](https://doc.traefik.io/traefik/getting-started/faq/#what-are-the-forwarded-headers-when-proxying-http-requests)) |

```nginx
location / {
    proxy_pass http://grelot:29252;
    proxy_set_header Host $http_host;
    proxy_set_header X-Forwarded-For $remote_addr;
    proxy_set_header X-Forwarded-Proto $scheme;
}
```

Agents that run on the machine of the proxy use the address of the proxy as well. A call from there that comes to the server directly does not say how it came, so the server refuses it.

If you named a wrong address, the server may refuse everybody. `docker exec grelot /grelotd admin reset-reach` forgets every proxy, the certificate from outside and the names for monitoring. The server then answers at port 29250 as before, and you begin again at step 1.

### What a save refuses

The server refuses a save that would close the way you came by, and says which other way to take. It also refuses a file that it cannot use as a certificate, and says why.

## After a restore

A backup brings the settings of its day back, and they can keep things for a shorter time than you want today. So after a restore nothing ends and no backup is removed until you have said that the settings are right. The same holds after `store back`, and for a new store beside older backups.

At what hour a backup is made, how many stay and where they lie does not come with a backup. That stays as it is on this server. If you kept 30 backups and bring one of them to a new server, that one keeps 7 until you say otherwise. Before you have confirmed the settings it removes none. `GET /api/status` has the condition `settings_unconfirmed` until then.

1. [Sign in](#sign-in-from-a-terminal), and read what the server goes by. The list also says in `deletes` how many things would be gone, and how old the oldest is.

   ```sh
   ask $url/api/settings/sections
   ask $url/api/settings/keeping
   ask $url/api/settings/backups
   ```

2. Save what is wrong, as shown at the top of this page.
3. Read the list once more, also when you have saved nothing. Its `tag` stands for all that you have seen, and each save makes another one.

   ```sh
   ask $url/api/settings/sections
   ```

4. Say that the settings are right, with that `tag`:

   ```sh
   ask -H "Account-Expect: $me" -H 'If-Match: "<tag>"' -X POST $url/api/settings/confirm
   ```

After that, everything that is there stays for one more day. So you can still put a number right.

## Move the settings to another server

`GET /api/settings/export` gives one file with all settings, and `POST /api/settings/import` takes it. `POST /api/settings/import/check` with the same file says what it would change, and changes nothing. The sections `backups` and `log` belong to each server, so a file does not change them.

`GET /api/settings/changes` says who changed which field and when. A machine stands there by the label of its key.
