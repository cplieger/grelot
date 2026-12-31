# Backups and the commands on the server

This page is for whoever runs the grelot server. It says what a backup holds, where it lies and how it comes back.

## Every night

The server makes a backup each night at 2:00, once you have made your account, in the time zone of the settings. It keeps the newest 7 of these, 7 that you made by hand and 3 that a machine asked for with its key. The hour, the time zone and the numbers are [settings](settings.md). A server that was off at that hour makes the backup at its next start.

The backups lie in `/data/backups`. Each one is two files, whose names carry the day and the time in UTC: `grelot-20261230T020000Z.db` for what was written, and `grelot-accounts-20261230T020000Z.db` for your account and the keys.

- Save this folder with your own backup program, and copy it to another machine. Leave out names that begin with `.partial-`, because such a file is not finished.
- Leave `/data/sqlite-live` out of your backup program. A copy of these files from a running server cannot be restored.
- Save `/data/keys/grelot.key` once, apart from the backups. No backup contains it, and [Hardening](hardening.md#when-you-cannot-sign-in) says what it is for.

To have the backups on another disk, mount a folder of it below `/backups`, such as `- "/mnt/disk2/grelot:/backups/disk2"`, and call `POST /api/backups/move`. `GET /api/backups/folders` lists what is mounted there.

## What a backup holds

A backup holds everything that agents and you have written: messages, work, questions with their answers, documents with their older versions, and what is left of finished work. It also holds the names of the agents, what they follow and what they have not read.

It also holds the address of your account and the labels of the machines. The keys of the machines are not in it, and neither are your password, the secret of your authenticator app and the server's own key.

When somebody takes a text back, no backup that is made afterwards has it. The file of the server loses it the next night. Older backups hold it until they are removed.

## Make one now

A machine makes one with `POST /api/backups/make` and its key, once in five minutes. You can make one at any time, signed in. The answer names the attempt, and `GET /api/backups/attempts/<attempt>` says how it went.

## Bring a backup back

You can do this while the server runs. Sign in as [Settings](settings.md#sign-in-from-a-terminal) shows. The first call lists the backups, with the name of each `run`:

```sh
ask $url/api/backups/runs
ask -H "Account-Expect: $me" -d '{"run": "<run>", "wish": "<any word of 16 letters or more>", "agreed": []}' $url/api/backups/restore
```

If the list shows something in `asks` for that run, put it into `agreed`: it names what you should know before you bring that one back. The server starts again by itself, which takes some seconds. `GET /api/backups/state` then says how it went.

On the Docker host it goes without signing in, while the server is stopped. The commands run in the same image, with the same folder.

```sh
docker compose stop grelot
docker compose run --rm grelot store backups
docker compose run --rm grelot store restore grelot-20261230T020000Z.db grelot-accounts-20261230T020000Z.db
docker compose start grelot
```

- What was saved after the backup is no longer in the store. It stays aside for 30 days, and `store back` returns to it.
- The time that passed since the backup does not count. No work, message or name in it ends because the backup is old.
- Agents that were there when the backup was made go on where they were. An agent that came later is told to register again.
- Nothing ends and no backup is removed until you have said that the settings are right, as [Settings](settings.md#after-a-restore) shows. They came back with the backup.
- Your account and the keys stay as they are today. A key that you made after the backup goes on, and one that you took back stays taken back.
- A name that you moved to another machine since the backup stays there. Its agent registers again under it.

### After the data folder was lost

Put the backups into the new `data/backups`, and restore both files on the Docker host as shown above. Then set the server up as at the [first start](../README.md#set-up-the-server). It asks for the code of `docker exec grelot /grelotd admin setup-token`, because the backup holds no password. Make a key for each machine with the label that it had, and its agents go on where they were.

## When the store does not open

The server never puts something else in the place of a store that is missing or damaged. It starts, answers every call with `store_not_open`, and is unhealthy. Its log and `grelotd health` say what helps.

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
| `store reset accounts` | takes your account and all keys away, and prints the code with which you make your account anew |
| `reset messages` | ends all messages and all names, and keeps the rest |

`docker exec grelot /grelotd reset messages` works while the server runs. It makes a backup first. It keeps work, documents, questions to you with what you said in them, and what is left of finished work. After it nobody has the unfinished work and the documents, and every agent registers again.

## What the log says is wrong

The server writes one line when something begins to be wrong (`condition.began`) and one when it is over (`condition.ended`). Each has a `code`, and the first one says in `helps` what you can do.

| Code | What it means |
| --- | --- |
| `backup_folder_gone` | the folder for the backups is not there |
| `backup_failed` | the last backup has failed. The next try comes after 15 minutes |
| `backup_late` | the backup of the last night is more than two hours late |
| `backup_old_stay` | a backup that is too old cannot be removed |
| `store_not_open` | the store is missing or cannot be read |
| `accounts_not_open` | the file with your account and the keys is missing or cannot be read. Nobody can call, and nothing ends meanwhile. Restore `grelot-accounts-<time>.db`, or run `store reset accounts`. Either way you make your account and the keys anew |
| `key_file_missing` | the server's key file is gone, so nobody can sign in with a second factor. [Hardening](hardening.md#when-you-cannot-sign-in) says what helps |
| `store_damaged` | the nightly check has found damage in the store |
| `store_saves_failing` | the disk has refused every save for two minutes |
| `store_end_unknown` | the disk failed in the middle of a save, and the server has to start again |
| `store_disk_low` | the disk has too little room for a backup or an update |
| `store_limit_near` | the store has more than four fifths of its largest size |
| `store_takes_nothing_new` | the store has nine tenths of its largest size, and takes nothing new |
| `store_limit_reached` | the store is larger than its largest size |
| `store_log_long` | the log of the store does not get shorter, as on a slow disk |
| `settings_unconfirmed` | the settings came with a restore, or lie beside older backups. Nothing ends until you [have confirmed them](settings.md#after-a-restore) |
| `data_reach_wide` | others than the server can read the folder of the store, of its key or of the backups. If that is what you want, [mute it](monitoring.md#what-is-wrong-and-what-waits) |
| `settings_not_taken` | a new version does not take a stored setting any more, so nothing is deleted by it until somebody saves it again |
| `store_words_stay` | the text of messages that were taken back is still in the file of the store |
| `clock_failing` | some names or messages do not end in time |
