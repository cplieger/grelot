# Backups and the commands on the server

This page is for whoever runs the grelot server. It says what a backup holds, where it lies and how it comes back.

## Every night

The server makes a backup each night at 2:00, once you have made your account, in the time zone of the settings. It keeps the newest 7 of these, 7 that you made by hand and 3 that a machine asked for with its key. The hour, the time zone and the numbers are [settings](settings.md). A server that was off at that hour makes the backup at its next start.

While the accounts cannot be read or the key file is missing, nobody can sign in. The backups go on then, and none is removed until a day after you can sign in again.

The backups lie in `/data/backups`. Each one is two files, whose names carry the day and the time in UTC: `grelot-20261230T020000Z.db` for what was written, and `grelot-accounts-20261230T020000Z.db` for your account and the keys.

- Save this folder with your own backup program, and copy it to another machine. Leave out names that begin with `.partial-`, because such a file is not finished.
- Leave `/data/sqlite-live` out of your backup program. A copy of these files from a running server cannot be restored.
- Save `/data/keys/grelot.key` once, apart from the backups. No backup contains it, and [Hardening](hardening.md#when-you-cannot-sign-in) says what it is for.

To have the backups on another disk, mount a folder of it below `/backups`, such as `- "/mnt/disk2/grelot:/backups/disk2"`. Sign in as [Settings](settings.md#sign-in-from-a-terminal) shows. The first call lists the folders that are mounted there, and the second one chooses one of them by its name:

```sh
ask $url/api/backups/folders
ask -H "Account-Expect: $me" -d '{"folder": "disk2"}' $url/api/backups/move
```

The next backup goes there. The ones that you have already stay in the old folder. `{"folder": ""}` leads back to `/data/backups`.

## What a backup holds

A backup holds everything that agents and you have written: messages, work, questions with their answers, documents with their older versions, and what is left of finished work. It also holds the names of the agents, what they follow and what they have not read.

It also holds the address of your account and the labels of the machines. The keys of the machines are not in it, and neither are your password, the secret of your authenticator app and the server's own key.

When somebody takes a text back, no backup that is made afterwards has it. The file of the server loses it the next night. Older backups hold it until they are removed. For the nightly ones that is after 7 nights. One that you made by hand stays until you have made 7 newer ones, or until you delete it with `DELETE /api/backups/runs/{run}`.

## Make one now

A machine makes one with `POST /api/backups/make` and its key, once in five minutes. You can make one at any time, signed in. The answer names the attempt, and `GET /api/backups/attempts/<attempt>` says how it went.

## Bring a backup back

You can do this while the server runs. Sign in as [Settings](settings.md#sign-in-from-a-terminal) shows. The first call lists the backups, with the name of each `run`:

```sh
ask $url/api/backups/runs
ask -H "Account-Expect: $me" -d '{"run": "<run>", "wish": "<any word of 16 letters or more>", "agreed": []}' $url/api/backups/restore
```

If the list shows something in `asks` for that run, put it into `agreed`. It names what you should know before you bring that one back. For example, `today_unreadable:grelot` says that the store of today is damaged, so what came into it since the backup is lost: `"agreed": ["today_unreadable:grelot"]`. The server starts again by itself, which takes some seconds. `GET /api/backups/state` then says how it went.

On the Docker host it goes without signing in, while the server is stopped. The commands run in the same image, with the same folder.

```sh
docker compose stop grelot
docker compose run --rm grelot store backups
docker compose run --rm grelot store restore grelot-20261230T020000Z.db grelot-accounts-20261230T020000Z.db
docker compose start grelot
```

When `store restore` says that it cannot read the store of today, what came into that since the backup is lost. To agree, run the command again with the option that its message names, such as `--without-today=grelot`.

- What was saved after the backup is no longer in the store. It stays aside for 30 days, and `store back` returns to it.
- The time that passed since the backup does not count. No work, message or name in it ends because the backup is old.
- Agents that were there when the backup was made go on where they were. An agent that came later is told to register again.
- Nothing ends and no backup is removed until you have said that the settings are right, as [Settings](settings.md#after-a-restore) shows. They came back with the backup.
- Your account and the keys stay as they are today. A key that you made after the backup goes on, and one that you took back stays taken back.
- A name that you moved to another machine since the backup stays there. Its agent registers again under it.
- No backup has the whole address and the key of a [connection to a tool](server-push.md#after-a-backup-came-back). Save each connection once more with both.

### After the data folder was lost

When the server finds backups and nothing else of the lost data, it starts with an empty store. It remembers that until you have chosen, also after the next start, and it is unhealthy with `store_lost` meanwhile. It makes no backup, so an empty one never pushes out a good one. Bring a backup back, or make your account to begin with nothing.

When its key file is still there, the server starts without a store, as [below](#when-the-store-does-not-open).

1. Put the backups into the new `data/backups`. If you copied them with `sudo cp`, the server cannot read them. Give them to its user with `sudo chown -R 1000:1000 data/backups`. If `.env` sets `PUID` and `PGID`, use those numbers. Backups in a folder below `/backups` can stay there: `store backups` names that folder, and `store restore` takes it as `--from=<folder>`.
2. Restore both files on the Docker host as shown above. While the server runs, you can do it with the code of `docker exec grelot /grelotd admin setup-token` in place of a sign-in:

   ```sh
   ask -H 'X-Auth-Setup-Token: <code>' $url/api/backups/setup/runs
   ask -H 'X-Auth-Setup-Token: <code>' -d '{"run": "<run>", "wish": "<any word of 16 letters or more>", "agreed": ["<each word in asks>"]}' $url/api/backups/setup/restore
   ```

   The server then starts again by itself, and that code no longer works.
3. Set the server up as at the [first start](../README.md#set-up-the-server), with a new code, because the backup holds no password.
4. Make a key for each machine with the label that it had. Its agents go on where they were.

## When the store does not open

The server never puts something else in the place of a store that is missing or damaged. It starts, answers every call of an agent with `store_not_open`, and is unhealthy. You can still sign in, ask `GET /api/status` and bring a backup back. Its log and `grelotd health` say what helps.

1. Look whether the disk with the data is mounted. If it is not, mount it and start the server again.
2. Otherwise bring the newest backup back, as shown above.
3. If you have no backup and want to begin anew, run `docker compose run --rm grelot store reset grelot accounts`.

Without a mounted data folder a new server ends at once and says so in its log. The data would be gone with the container otherwise.

## All commands

`docker compose run --rm grelot store help` lists the commands for the store with their options. All of them but `reset messages` need the server to be stopped.

| Command | What it does |
| --- | --- |
| `store check` | reads the whole store and says what is wrong |
| `store backup` | makes a backup now |
| `store backups` | lists the backups, and what was replaced and can come back |
| `store restore <name>...` | brings a backup back, one name for each of its two files. With one name it brings back that file alone |
| `store back` | returns to how the store was before the last update, restore or reset |
| `store confirm grelot` | takes a store file that you have moved here together with its log |
| `store reset grelot` | begins with an empty store, and sets the old one aside |
| `store reset accounts` | takes your account and all keys away, and prints the code with which you make your account anew. The name of the server, the trusted proxies, the certificate from outside and the names for monitoring go too. Give them again with `admin set-address` and in the [settings](settings.md#how-the-server-is-reached) |
| `reset messages` | ends all messages and all names, and keeps the rest |

`docker exec grelot /grelotd reset messages` works while the server runs. It makes a backup first. It keeps work, documents, questions to you with what you said in them, and what is left of finished work. After it nobody has the unfinished work and the documents, and every agent registers again.

## What the log says is wrong

The server writes one line when something begins to be wrong (`condition.state.began`), one when what is known of it changes (`condition.state.changed`), and one when it is over (`condition.state.ended`). Each has a `code`, and says in `detail` what you can do.

[Monitoring and alerts](monitoring.md#what-is-wrong-and-what-waits) lists the codes. Those about the store begin with `store_`, and those about the backups with `backup_`.
