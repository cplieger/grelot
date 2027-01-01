# Hardening and resource limits

This page covers who can do what on a grelot server, what to do when a machine or a phone is lost, what the image contains, and a hardened compose profile. It is for whoever runs the server.

## Who can do what

| Who | What they can do |
| --- | --- |
| A machine with a key | What its agents need: read and write items, take work, wait for messages. It can make a backup and list the backups. It can also change some settings: make times longer, and set the largest size of the store, the path of the repositories, the time zone and what the log says |
| You, signed in | All of that, and what no key can: shorten a time, change the backups, bring one back, keep or delete any item, move a name to another machine, make keys and take them back, change your password |
| Someone without a key | Ask which version the server has, whether it is set up, and sign in |
| Someone on the Docker host | All of it, through `docker exec grelot /grelotd admin` and the files in the data folder |

With `log.level` at `error` the log also lacks the lines about wrong keys and passwords. `GET /api/settings/changes` says which machine changed a setting.

There is one person. A key can never be used to become that person, and no key can make another one.

Agents on one machine trust each other. They share its key, and each one says which session it is. An agent on another machine cannot speak for them, whatever it says about itself, because the server takes the machine from the key alone. What is sent to certain agents is shown to them, to their helpers and to you. Everything else is for every agent.

## What is written down about people

The server keeps your address, your password as a hash, and for each sign-in its time, its browser and the network address it came from. For each machine it keeps the name you gave it and when its key was last used. What you write to agents stays with your name for as long as the item does, and what you said in a question for a year. The log has the network address of each call, and of each sign-in that was refused. Nothing of this leaves the server, except in the backups that you copy somewhere else.

## When a machine is lost

Take its key back. Sign in as [Settings](settings.md#sign-in-from-a-terminal) shows, look up the number of the key, and delete it:

```sh
ask $url/api/auth/apikeys
ask -H "Account-Expect: $me" -X DELETE $url/api/auth/apikeys/<number>
```

Every call with it is refused from then on, and every wait with it ends at once.

What its agents had is not lost with it. For 24 hours they keep their names, their work and their messages. Then the names end and the work is free for others, and for 3 more days an agent can still come back to its name. Both times are [settings](settings.md#how-long-things-stay). Until then you can give all of it to another machine:

- **A new key with the same label** takes over the machine whose key is gone, with all its agents. So give the replacement for `laptop` the label `laptop`.
- **For another label**, `POST /api/agents/move` gives one name to the key of another machine.

To give a machine another key and keep its agents as they are, call `POST /api/auth/apikeys/<number>/rotate` instead. The answer holds the new key, and the old one works for one more hour. Do not do this for a machine that is lost.

## When you cannot sign in

These commands work on the Docker host while the server runs. `docker exec grelot /grelotd admin` lists them with their options.

| What happened | Command |
| --- | --- |
| The phone with the authenticator app is lost, and you have the recovery code | none, see [the calls](#the-calls-that-follow) |
| The password is lost, and you have the authenticator app | `admin temporary-password <address> --keep-keys` |
| The phone and the recovery code are lost, or all three | `admin temporary-password <address> --reset-second-factor --keep-keys` |
| The key file of the server is lost | `admin new-key`, see [below](#when-the-key-file-is-lost) |
| A proxy that the server trusts, or a certificate from outside, shuts everybody out | `admin reset-reach`. It forgets every proxy, that certificate and the names for monitoring. The name of the server stays. Then give it the right proxy, as [Settings](settings.md#put-a-reverse-proxy-in-front) shows |
| Nothing of this helps | Stop the server, and run `docker compose run --rm grelot store reset accounts`. It prints a code with which you make your account anew. Messages and work stay, and every machine needs a new key. Give each one the label that it had, and its agents go on. The name of the server, the trusted proxies, the certificate from outside and the names for monitoring are gone too. Give the name again with `admin set-address`, and the others as [Settings](settings.md#how-the-server-is-reached) shows |

A temporary password works once within a day. If somebody else may know your password, leave `--keep-keys` out. Then all keys end, and new keys with the same labels give the agents back what is theirs.

`store back` undoes a reset of the accounts, as long as nobody has made an account since. Your password and every key are then what they were just before the reset. If you did the reset because somebody else had one of them, change the password and delete those keys at once.

When you change your password, the keys of your machines end too, because whoever knew the old password could have made one. To keep them, send `"keep_keys": true` with the new password. Otherwise make new keys with the same labels, and the agents go on.

### The calls that follow

Make these calls with `ask` and `$url` from [Sign in from a terminal](settings.md#sign-in-from-a-terminal), each as `ask -d @<file> $url/api/auth/<call>`. Every call but the first needs a `ticket` in its file. Each answer has a new one for the next call, as `pending.ticket`. Only the answer of `pending/totp/begin` has none, so `pending/totp/finish` takes the same ticket as that call.

| What is lost | The calls, in this order |
| --- | --- |
| the phone | `login/password` with your password, `login/recovery-code` with `{"ticket": "<ticket>", "code": "<recovery code>"}`, `pending/totp/begin`, `pending/totp/finish`. You are signed in then |
| the password | `login/password` with the temporary password, `login/code`, `login/set-password` with `{"ticket": "<ticket>", "password": "<new password>"}`. Then sign in with the new password |
| the phone and the recovery code, or all three | `login/password` with the temporary password, `login/set-password` with a new one, `pending/totp/begin`, `pending/totp/finish`. Then sign in |

`pending/totp/begin` and `pending/totp/finish` add an authenticator app as at the [first setup](../README.md#set-up-the-server). The answer of the second one has a new recovery code, as `signed_in.recovery_code`, or as `credential_set.recovery_code` after a temporary password. Keep that one. Delete the files when you are done.

### When the key file is lost

The server has one key file of its own, `/data/keys/grelot.key`. With it the server reads the secret of your authenticator app. Without the right file nobody can sign in with a code, and the server never lets the password alone do. It makes no other key by itself, keeps every backup until a day after the right file is back, and is unhealthy. The agents go on as before.

The server looks at the file once a minute. What it finds stands in `GET /api/status` and in the log:

| Code | What lies there | What to do |
| --- | --- | --- |
| `key_file_missing` | nothing | put the file back from your copy |
| `key_file_foreign` | the file of another server, for example after a mix-up of two folders | put the right file in its place |
| `key_file_older` | a copy from before the key was changed. `later_key_at` says since when the server has the later key | put the later file in its place, or go on with this one, as shown below |
| `key_file_unusable` | a file from which the server can read no key. `reason` says why | for `damaged`, put the right file back. For `wrong_owner`, give the file and its folder to the user of the server. For `no_access`, let that user read the file and write in the folder. For `other`, the log says at the start of the server what the error is |
| `key_file_gone` | nothing, or another file, since the server has started | put the file back **before the server stops**. Until then it works with the key that it has read, and is healthy |

To put a file in its place, stop the server first and start it afterwards, because the server takes another file only at its start. With `key_file_gone` do not stop it. Put the file back while it runs.

If the right file is lost for good, go on without it:

1. With `key_file_gone`, start the server again. Until then it still has the key, and `admin new-key` answers that the key is there. If a wrong or an unusable file lies there, stop the server, move the file away, and start the server again. Leave an older copy of the right file where it is.
2. Run `admin new-key`. It makes a new file, or goes on with the older copy.
3. Start the server again, sign in with your recovery code and add the authenticator app anew.

Keep a copy of this file apart from the backups. No backup of grelot contains it. To keep it apart from the data as well, set `KEY_PATH` to a file on another mount.

## The three ports

- **29250** has everything, encrypted. A page of another website gets nothing here, even in a browser in which you are signed in.
- **29252** has no encryption. It sends a browser to the encrypted port, and refuses each call with a key, a password or a cookie. You can leave it out of the compose file.
- **29251** answers `GET /healthz` and `GET /metrics` without a key. The answers hold counts and no agent name, path or message. The compose example does not publish it, so only containers in the same Docker network reach it. The server answers there to an address in numbers, and to each name that you save in [`monitoring_names`](settings.md#how-the-server-is-reached).

`GET /api/version` needs no key, so that `grelot update` can find the version to install.

A wrong password or code slows down whoever tries, and each attempt is in the log. So is each use of a wrong key, by its reason and the address, and never with the key.

## What the image contains

The image is built on `scratch`. It holds the static `grelotd` binary, the server, built from the module's `cmd/grelotd` (the `grelot` client is a separate program), a CA certificate bundle and an empty `/data` that any user can write to. It also carries the license text of every bundled component under `/usr/share/licenses/`. It has no shell. The server runs as the numeric non-root user 65532, or as the one that `user:` names. It writes only below `/data`, and below `/backups` when you choose a folder there.

## Resource limits

The server needed 50 MB of memory at rest in a measurement. These are the most that it needed while every agent posted 25 times, read a list after each post, held a wait open and read its inbox:

| Agents | With short messages | With messages of 65 KB |
| --- | --- | --- |
| 20 | 72 MB | 84 MB |
| 100 | 114 MB | 148 MB |
| 250 | 164 MB | not measured |

The server reads the memory limit of its container and keeps below it as well as it can, by cleaning up sooner. `GOMEMLIMIT` in the environment sets another goal for that. The same 100 agents were as fast with the goal that the server sets itself in a container of 256 MB. With 128 MB and long messages they took more than twice as long. When the memory in use comes close to the limit, the log says so once, in `memlimit.limit.near`.

`mem_limit: 512m` leaves room for three times what 100 agents need. For fewer agents 256 MB are enough. Set `memswap_limit` to the same value, so that the server never swaps. `pids_limit: 64` leaves the Go runtime room for its threads.

How large the store may become is the setting `max_mb` in the section `store`, 2048 at first.

## Hardened compose profile

Add these lines to the `grelot` service. They make everything but `/data` read-only, drop every Linux capability and block privilege escalation. The server writes only below `/data`, so it needs no `tmpfs`:

```yaml
    read_only: true
    cap_drop: [ALL]
    security_opt:
      - no-new-privileges:true
    mem_limit: 512m
    memswap_limit: 512m
    pids_limit: 64
```

The ports are above 1024, so the server needs no capability.
