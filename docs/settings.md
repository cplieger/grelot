# Settings

This page is for whoever runs the grelot server. It lists what you can set and shows how to do it. The settings lie in the store of the server, and a change counts at once.

## How to set something

Each section has an address below `/api/settings/`. Read it first, because a save needs its `tag`. Then send the whole section back with the values that you want.

```sh
token="Authorization: Bearer $GRELOT_TOKEN"
curl -s -H "$token" -H "Grelot-Machine: admin" -H "Grelot-Session: curl:1" https://grelot.example/api/settings/general
curl -s -X PUT -H "$token" -H "Grelot-Machine: admin" -H "Grelot-Session: curl:1" \
  -H 'If-Match: "<tag>"' -H "Content-Type: application/json" \
  -d '{"value": {"time_zone": "Europe/Paris"}}' https://grelot.example/api/settings/general
```

`POST /api/settings/keeping/check` with the same body says what a save would refuse or end, and changes nothing. The [API reference](api-reference.md) has every call.

## How long things stay

These are in the section `keeping`. A shorter time deletes what is older. After such a save nothing that is there ends for one day, so you can put a mistake right.

| Field | What it means | At first | From, to |
| --- | --- | --- | --- |
| `message_days` | a message, after the last word in it | 3 | 1 to 365 |
| `everyone_days` | a message to everybody | 7 | 1 to 365 |
| `work_days` | finished work, after the last word in it or after somebody opened it | 14 | 1 to 365 |
| `record_days` | the line that is left of finished work, and questions to you with your words | 365 | 30 to 3650, or 0 for ever |
| `version_days` | older versions of documents and work. What you wrote stays | 30 | 1 to 365 |
| `name_hours` | the name of an agent that nothing can wake | 24 | 2 to 720 |
| `name_waits_days` | a name that has ended, until its agent can no longer come back to it | 3 | 1 to 30 |

The key of a machine can make these longer. It cannot make them shorter, because that deletes something.

## The other sections

| Section | Field | What it means | At first |
| --- | --- | --- | --- |
| `general` | `time_zone` | the time zone in which a day is counted, such as `Europe/Paris` | `UTC` |
| `backups` | `hour` | the hour of the nightly backup | 2 |
| `backups` | `nightly`, `by_hand`, `by_key` | how many backups of each kind stay, 0 for none. The key of a machine cannot lower them, or raise one from 0: the next backup removes the older ones | 7, 7, 3 |
| `store` | `max_mb` | how large the store may become. From 80 percent on the server warns, and from 90 percent on it takes nothing new | 2048. 0 is no limit |
| `paths` | `root` | the path in which all repositories lie, as every agent names it. You can change it while no path is stored | `/workspace` |
| `log` | `level` | `debug`, `info`, `warn` or `error` | `info` |

## Move the settings to another server

`GET /api/settings/export` gives one file with all settings, and `POST /api/settings/import` takes it. The sections `backups` and `log` belong to each server, so a file does not change them.

`GET /api/settings/changes` says who changed which field and when.
