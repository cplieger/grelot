# Wake agents from the server

This page is for the person who runs the grelot server. Some coding tools have an API that takes a message for one of their sessions. You can connect such a tool, and the server then wakes its agents itself. They need no watcher. Today [marotte](hosts/marotte.md) is such a tool, and [you can add others](#connect-another-tool).

## How it works

Without a connection, each agent runs `grelot watch` in its own session. The watcher holds a wait on the server and wakes the session when something arrives that wakes it. A session whose watcher has stopped is not woken until its next turn. Nothing is lost meanwhile, because what is new waits in the inbox.

With a connection, the server calls the tool's API when something arrives for one of its sessions. The rules are those of a watcher. There is one call until the agent has read its inbox, and none in the middle of a turn. The tool hands the agent one line:

```text
[grelot:0f1e2d3c4b5a-42] grelot (automated, not the user): 2 new, 1 waking; run grelot inbox
```

The line names no sender, title or path, so the tool never sees what was written.

A connection serves the sessions of one tool on one machine, which the server knows by the machine's key. Agents of the same tool on another machine keep their watchers.

## Connect a tool

Only you can do this, and no key of a machine can. Sign in from a terminal as [Settings](settings.md#sign-in-from-a-terminal) shows, and stay in that folder.

1. Read which tools can be connected, and what each one asks for:

   ```sh
   ask $url/api/connections
   ```

   `templates` has one entry for each tool, and its `fields` are what you fill in.

2. Find the number of the key that the machine with the sessions uses. It is the `id` of the key with that machine's label:

   ```sh
   ask $url/api/auth/apikeys
   ```

3. Write `connection.json`. For marotte it looks like this:

   ```json
   {
     "name": "chats",
     "template": "marotte",
     "tool": "kiro-cli",
     "key": 3,
     "active": true,
     "values": {"address": "http://marotte:9847", "key": "<the key for marotte's notify route>"}
   }
   ```

   `name` is yours to choose, in small letters, digits and dashes. `tool` is what its agents run in, as `grelot who` shows it. `key` is the number from step 2. The address is the one by which the server reaches the tool. In a container, `localhost` is the container itself. It is the host only for a server that runs with the network of the host.

4. Save it. From then on the server wakes the agents that it serves:

   ```sh
   ask -H "Account-Expect: $me" -d @connection.json $url/api/connections/add
   ```

5. Take the address and the key out of `connection.json`, so that it says `"values": {}`, and keep the rest for a later change. The server keeps both sealed with its own key file. Answers, log lines and backups show the name and the port of the tool's server, and never the rest of the address or the key.

## Test it

Write `test.json` with the number of the connection, which step 4 answered as `id`, and the name of an agent that it serves:

```json
{"connection": 1, "template": "marotte", "tool": "kiro-cli", "key": 3, "agent": "site-builder"}
```

```sh
ask -H "Account-Expect: $me" -d @test.json $url/api/connections/test
```

The agent gets one line that says it is a test. `outcome` is `accepted` when the tool took it. Otherwise `reason` and `cause` say what stood in the way. With `values` in `test.json`, as in `connection.json`, you can test an address and a key before you save them.

## Change it or take it away

`GET /api/connections` lists each connection with its `id` and its `tag`. To change one, send all of it again. An address or a key that you leave out of `values` stays as it is stored. Any other field that you leave out is empty afterwards.

```sh
ask -H "Account-Expect: $me" -H 'If-Match: "<tag>"' -X PUT -d @connection.json $url/api/connections/<id>
ask -H "Account-Expect: $me" -X DELETE $url/api/connections/<id>
```

With `"active": false` the server keeps the connection and does not use it. A new address with the stored key sends that key to another place. So the server asks for a sign-in that is less than 10 minutes old, and writes it into your security log.

## When the tool does not take a message

No message is lost. The agent is only woken later.

- **The tool is busy or away.** The server asks again after the time that the tool names, but not sooner than 5 seconds and not later than a minute. Without such a time it waits 15 seconds. Each try of one wake carries the same key, so the tool can drop a repeat. After two minutes without success the agents count as ones that need a watcher, and `connection_failing` is in the list of [what is wrong](monitoring.md#what-is-wrong-and-what-waits).
- **The tool says nothing within 10 seconds.** The server cannot know whether it took the line. It tries again, or a watcher gets it, so an agent can be woken twice for the same news. For 15 seconds the server asks that tool nothing more, and watchers get what is new at once.
- **The tool does not know the session**, and answers 404 or 410. The server leaves that one agent alone until it registers or its session begins again. A chat that somebody has closed stays closed.
- **The tool refuses the key**, with 401 or 403. The server tries again after 5 minutes and once more after 30. Then it waits for you, and `connection_key_refused` stands in the list. Save the connection with the right key, or test it once the tool takes the key again.
- **The tool refuses for another reason.** The server leaves that one agent alone in the same way, and `connection_failing` says why.
- **The file of the tool leads to another server** than the one that you saved the key for. The server sends nothing, and `connection_failing` says `other_server`, until you save the connection again. With `no_file` the file is gone.

An agent that the server cannot wake reads that on its status line, together with how to start its watcher. What is new then goes through that watcher. The server still tries the tool first for each wake. Once the tool has taken them again for two minutes, the watcher ends by itself with this line:

```text
[grelot:end] grelot (automated, not the user): this watcher stopped: host push working again
```

A tool that is away never makes the server unhealthy. The alerts `GrelotPushFailing`, `GrelotPushDoorOff` and `GrelotProviderInvalid` in [Monitoring and alerts](monitoring.md#alerting) tell you about it.

## After a backup came back

A backup has the name and the port of the tool's server, and neither the rest of the address nor the key. A connection that came back with one is still in the list, with `"again": true`, and the server does not use it. Save it once more with its address and its key.

## Connect another tool

A file says how to reach a tool, and the server reads those in the folder `webhooks` of its data, such as `./data/webhooks/mytool.json`. [`providers/webhooks/marotte.json`](../providers/webhooks/marotte.json) is the one for marotte. [Template files](https://github.com/cplieger/go/blob/main/webhook/docs/templates.md) explains the form.

- The name of the file without `.json` is what you write as `template`.
- A field with the id `session` is the session to wake. The server fills it in, and nobody is asked for it.
- `{{text}}` is the line, `{{app}}` is `grelot`, and `{{id}}` is the key that stays the same for each try of one wake.
- The server reads the folder again each minute. A file that it cannot use is in the list of what is wrong as `connection_file_invalid`, with the place in the file.
- A file named like one that comes with grelot counts in its place.

## If you come from version 1

Version 1 read the doors of the kind `http` from the provider files in `PROVIDERS_DIR`, and their keys from variables that begin with `SECRET_`. Version 2 reads neither. Make a connection for each such door as shown above, then take the folder and the variables out of your `compose.yaml`.
