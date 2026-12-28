# Provider files

A provider file describes one coding tool as data. It says how grelot tells the tool's shells apart, where its session id lives, how a message wakes a session, and how its hook events are spelled. No tool is named in grelot's code, so a new tool, or a change to a known one, needs only a new or replaced file.

The files of the known tools ship inside the client, listed under [`providers/`](../providers). Each page under [`hosts/`](hosts/README.md) says which one it uses and why the file says what it says. Read this page to replace one or write one for another tool.

## Where the files are read

The client reads two layers, and a file in the second replaces the first's file of the same name whole:

1. The shipped files, built into the program.
2. The `providers` folder beside `config.json`, in the config folder that [the client page](client.md#2-write-the-config-file) lists.

Only `*.json` files at the root of a folder count. A symlink is read as its target. A dangling one, or a folder that cannot be read, stops every command. A file with a mistake stops only the commands that need it, and they say what is wrong in it.

The server reads a third folder, [its own](#the-servers-folder), for the `http` doors it pushes through.

## Check a file

```sh
grelot provider check ~/.config/grelot/providers/mytool.json
```

It exits with 0 when the file is right. Otherwise it exits with 1 and prints a line for each problem, which names the key and never quotes the file. It also renders every JSON template against sample values that hold quotes, backslashes, line ends and a control character, and fails one whose output is not JSON. A JSON template is one whose text starts with `{`, or an `http` body sent as a JSON content type.

## The file

```json
{
  "name": "mytool",
  "evidence": "documented",
  "detect": {"env": ["MYTOOL_SESSION_ID"]},
  "session": {"env": "MYTOOL_SESSION_ID", "stdin": "session_id"},
  "doors": [
    {
      "name": "background",
      "transport": "exit",
      "start": "run `grelot watch --door background` in the background"
    }
  ],
  "hooks": {
    "session_start": {
      "event": "SessionStart",
      "outputs": {"context": {"text": "{{.Context}}"}}
    }
  },
  "notes": "docs/hosts/mytool.md"
}
```

The file is JSON in UTF-8, or in UTF-16 with a byte order mark at its start, which Windows PowerShell 5.1 writes with `>` and `Out-File`. JSON has no comments, so keep your remarks in `notes` or in a file beside it. A length of time is written as `"45s"` or `"10m"`.

Values are read as written. A `${...}` reference is refused, so a file never pulls a value out of an agent's shell. A key that grelot does not know, a key given twice, or a key of another transport on a door is refused by its name. A key left out and a key that is empty are two things: [a file that builds on another](#extending-a-file) inherits the first and clears the second.

| Key | Required | What it holds |
| --- | --- | --- |
| `name` | yes | The provider's name: lowercase letters, digits and `-`, 2 to 48 characters, starting with a letter or digit. It is the file name without `.json` |
| `extends` | no | Another provider this file [builds on](#extending-a-file) |
| `evidence` | no | Where the file's facts come from: `measured` (recorded from the tool itself), `documented` (from its documentation only) or `unverified` |
| `detect` | no | How the client recognizes the tool's shells |
| `session` | no | Where the tool keeps its session id |
| `one_shot` | no | How a hook tells a [one-shot run](#one_shot) of the tool from an interactive session |
| `output_limit` | no | How many characters of a command's output the tool shows its agent, 30,000 by default. `grelot inbox` prints no more than that at once |
| `doors` | no | How a message wakes one of the tool's sessions |
| `hooks` | no | The hook events the tool offers, by role |
| `notes` | no | Free text, such as the page that explains the file |

### `detect`

`detect.env` lists environment variables the tool sets in the shells it starts. A command picks the provider that matches the most of them. When several tie, the one whose `session.process` names the nearest ancestor process wins, if every tied file names one. Otherwise the command stops and asks for `--provider=<name>` or for `provider` in the client config, which always win.

A file with no `detect` is chosen only by name.

### `session`

| Key | What it holds |
| --- | --- |
| `env` | The variable that holds the session id in the agent's shell. Without it an agent of this tool can have no name, because grelot cannot tell its sessions apart |
| `stdin` | The path of the session id in the JSON a hook reads on stdin, such as `session_id` |
| `hooks_without_env` | `true` for a tool that leaves `env` out of its hook processes, so a hook acts for the `stdin` session. A value of `env` such a hook finds was inherited from the shell of another session that started the tool, and the hook ignores it. Without this key, a hook that finds no `env` belongs to another tool and does nothing. Needs `env` and `stdin` |
| `process` | Names of the tool's process, such as `["mytool", "mytool.exe"]`. It breaks a tie in detection, `one_shot.args` reads the arguments of these processes, and a watcher stops when the one that started it is gone |
| `record` | Where the tool keeps a record for each session, for a tool whose subagents, workflow steps or forks run hooks under their own session id while their shells carry the parent's |

`record` keys:

| Key | What it holds |
| --- | --- |
| `dir_env`, `dir_default` | The variable that names the tool's state folder, and the folder used when it is unset, where `~` is the home folder. One of them is required |
| `glob` | The record file's path under that folder, a template that reads only `{{.HookSession}}`, the hook's own session id |
| `parent`, `reason` | The JSON fields of the record that hold the parent session and why the session was made |
| `same_agent` | Reasons that mean the same agent going on in a new session, such as a rewind. Any other reason with a parent is a second agent beside the first |
| `same_agent_note` | A line printed once to a session `same_agent` matched, for what the user must do about it |

### `one_shot`

A one-shot run takes one prompt and exits, usually as another agent's tool call, such as `mytool --print "<prompt>"`. Nothing can reach it once it exits, so its hooks do not ask it for a name and do not hold its turn. Every command still works in it.

```json
{"one_shot": {"env": {"MYTOOL_MODE": ["print", "batch"]}, "args": ["--print", "-p", "--prompt="]}}
```

| Key | What it holds |
| --- | --- |
| `env` | Variables of the hook's environment and the values that mean a one-shot run. Any listed variable holding one of its values is enough. List only the tool's own variables, because a tool started from another tool's shell inherits that tool's |
| `args` | Arguments that mean a one-shot run. Needs `session.process` |

A hook reads the arguments of the tool's own ancestor processes: the nearest unbroken chain of processes named in `session.process`, so a run started from another tool's shell stops at that shell. Arguments after the program's name count, up to a `--`.

- An entry that starts with `-` is an option, matched whole, such as `-p`.
- One that ends in `=` also matches as a beginning, so `--prompt=` matches `--prompt=<text>`.
- One with a value after `=` matches written either way, so `--format=json` matches `--format=json` and `--format json`.
- Any other entry is a subcommand. It counts only as the first argument that is not an option, when every option before it carries its value after `=`. So `exec` matches `mytool exec` and `mytool --profile=work exec`, but not `mytool resume exec`, nor `mytool --profile exec`. grelot cannot tell whether an option written alone takes the next argument.

### `doors`

A door is one way a new message wakes a session. Each door has these keys, and then the keys of its transport:

| Key | Required | What it holds |
| --- | --- | --- |
| `name` | yes | The door's name, unique in the file, spelled like a provider name |
| `transport` | yes | `http`, `exec`, `stdout` or `exit` |
| `start` | no | How an agent starts this door's watcher. The first watcher door's line is quoted to an agent that no message can wake |
| `asset` | no | A companion file for the tool, a path inside the providers folder, such as `mytool/watch.json` |
| `notes` | no | Free text |

Every door sends one fixed line. It says how much is new and how much of that wakes, and names no sender, path or title:

```text
[grelot:0f1e2d3c4b5a-42] grelot (automated, not the user): 2 new, 1 waking; run grelot inbox
```

#### `http`

The server sends a request for each wake, so a tool with an API needs no watcher process. The server reads these doors only from [its own folder](#the-servers-folder).

| Key | Required | What it holds |
| --- | --- | --- |
| `url` | yes | A template with a literal scheme, host and port, and actions only in the path and query. No credentials in the URL |
| `body` | yes | The request body, a template |
| `headers` | no | Header names and value templates. Only a header value may call `secret` |
| `match` | no | Which agents the door serves: `provider` (this file's name when left out) and an optional `host`, the `machine` in each client's config |
| `dedupe_window` | when a template reads `.DedupeKey` | How long the receiver drops a repeated key, at least `"60s"` |
| `gone` | no | 4xx statuses that mean the receiver no longer has that session. 401 and 403 are not allowed here |

The request is a `POST` with a 10 second timeout and no redirects. Any 2xx counts as delivered. A 429, a 5xx, a timeout or a network error can be sent again with the same `.DedupeKey`.

#### `exec`, `stdout` and `exit`

The client's watcher, `grelot watch`, waits on the server and hands each wake over through one of these doors. `grelot watch --door <name>` picks one. With no `--door`, it takes the file's first one.

- **`exec`** runs `argv` for each wake, with no shell and no input or output, and goes on. `argv` is required, one template per argument, its first element the program. A run has 10 seconds. One that fails is run again for the same wake after 2 seconds, and once more after 5. When that fails too, the watcher stops with exit code 1.
- **`stdout`** prints `line` for each wake and goes on, for a tool that reads a background command's output as it comes.
- **`exit`** prints `line` and exits with 0, for a tool that wakes a session when a background command ends. The session starts the watcher again. A run cut short by SIGINT or SIGTERM prints `idle` and exits with 0 when the door has a `hold`, and otherwise prints `end` and exits with `end_exit`.

`stdout` and `exit` doors take these keys:

| Key | Default | What it holds |
| --- | --- | --- |
| `line` | `{{.Line}}` | What is printed for a wake |
| `end` | `line` | What is printed when the watcher stops for good, with `.Line` the end line |
| `end_exit` | `1` | The exit code after `end`, 0 to 255, when the agent has to do something about it |
| `hold` | none | How long one run waits before it prints `idle`, for a tool that polls the command. An `exit` door then exits with 0 |
| `idle` | none | What is printed when `hold` is over. `hold` and `idle` go together |

A session keeps one watcher. When a second one starts, the first ends with exit code 0, and the second goes on. The end line says in words why a watcher stopped:

```text
[grelot:end] grelot (automated, not the user): this watcher stopped: a newer watcher of this session has taken over
```

It ends with exit code 0 too when the session has ended or the program that started it is gone. It ends with `end_exit` when the agent has no name, when another session has taken the name, when somebody stops it, or after an error that waiting again would not pass. A server that does not answer, or answers 429 or 5xx, is waited out and never ends it.

### `hooks`

A tool's hook file wires each event to `grelot hook <provider> <role>`, and the provider file says what that role reads and prints. The hook files for the known tools sit in a folder of the provider's name under [`providers/`](../providers). A role the file leaves out does nothing, so a hook line that names it is harmless.

| Role | When it runs | What it does |
| --- | --- | --- |
| `session_start` | A session starts | Prints, as `context`, how the agent stands and the manual. A session without a name gets the command that gives it one instead, and a one-shot run nothing |
| `prompt` | A turn starts | Prints one line as `context`: what is new, whether a message can wake the agent, and what is asked of it. A turn that a wake has begun ends through `block` before the model runs, when that wake has nothing left to say |
| `stop` | A turn ends | Holds the turn once with `block` while something is unread that wakes, and once when no watcher runs that could wake the agent, for both reasons in one when both are so. That is said again only after a watcher has run, or after the server was started anew. A session without a name is held once in its life, so that it takes one. A one-shot run is never held. Prints a line for the user as `notice` when the server does not answer |
| `turn_end` | A turn ends some other way than `stop`, such as an error or an interruption | Tells the server. Prints nothing |
| `session_end` | A session closes | Tells the server, so that others see that the agent cannot be woken. Prints nothing |
| `subagent_stop` | A subagent ends that has a session of its own | Tells the server that this session has ended. Prints nothing |

Every role takes these keys:

| Key | What it holds |
| --- | --- |
| `event` | The tool's own name for the event. Required |
| `when` | Stdin paths and the values each must hold for the role to act, such as `{"reason": ["delete"]}` |
| `budget` | How long the role may wait for the server, for a tool that allows less than the default 10 seconds. A role that gets no answer in time holds nothing. Give the tool's hook a timeout of at least the budget plus the time the tool takes to start the hook, which is up to about 10 seconds on a slow Windows machine |

And these, by role:

| Key | Roles | What it holds |
| --- | --- | --- |
| `stdin.agent_id` | all | The stdin path of a subagent's id. A hook whose input holds one belongs to a subagent and never acts for its parent |
| `stdin.prompt` | `prompt` | The stdin path of the prompt text |
| `signal` | `prompt` | An RE2 pattern over the whole prompt, with a named group `(?P<line>...)`, for a tool that delivers a background line inside its own wrapper |
| `context_limit` | `session_start` | The most bytes of context the tool hands its model whole, from the tool's documentation, or `0` for no limit, which is the default. When the status line and the manual together go over it, a line that asks the agent to run `grelot help` stands in the manual's place. The count is of the rendered output, so a JSON wrapper counts |
| `source` | `session_start` | `path`, the stdin path of what started the session, and `goes_on`, the values that mean a session that goes on, such as a compaction. Its turn is still running then, so nothing is reported to the server |
| `stdin.active` | `stop` | The stdin path of the field by which the tool says that it has already gone on with this turn for a hook. A turn is held only once, so grelot holds none when it knows neither this nor `once_per_turn` |
| `once_per_turn` | `stop` | `true` for a tool that runs its stop hooks at most once per turn, so the hold ends the turn whether or not it blocks |
| `stdin.session` | `subagent_stop` | The stdin path of the session the subagent's own shell carries, for a tool whose subagent hooks name the parent at `session.stdin`. `session.stdin` when left out |

Outputs, under `outputs.context`, `outputs.block` and `outputs.notice`:

| Key | Default | What it holds |
| --- | --- | --- |
| `text` | required | What is printed, a template reading `.Context` in `context` and `.Reason` in `block` and `notice`, such as `"{\"decision\":\"block\",\"reason\":{{json .Reason}}}"` |
| `stream` | `stdout` | `stdout` or `stderr` |
| `exit` | `0` | The exit code after printing, 0 to 255 |

`session_start` takes `context`, `prompt` takes `context` and `block`, and `stop` takes `block` and `notice`. A role whose output is left out prints nothing for it, so a `stop` with no `block` never holds a turn.

#### Hooks that stop running

`hooks.lost_fix` is for a tool that can turn its hooks off with no sign to the agent, such as one that stops trusting a hook file once it changes. It holds what the user does to turn them back on, as one line starting with a verb, such as `re-trust grelot's hooks in /hooks`.

With it set, every hook run records in the client config folder that the tool's hooks ran on this machine, and in which session. When they have run on this machine in the past 30 days but never in this session, the status line of a command says so, with what the user has to do.

#### Hook-file versions

A hook file passes its own number with `--hooks=<n>`, from 0 to 99. One without it counts as 0. `hooks.version` in the provider file says which number the current hook file passes, `0` by default.

When an older hook file runs, the agent hears it once on each machine, and `grelot version` and `grelot update` say it too:

```text
grelot: the hook file of mytool on this machine is number 1, and this program comes with number 2. Ask the user to put the new one in its place: docs/hosts/mytool.md in the grelot repository shows how
```

## Templates

Door keys and hook outputs are Go [`text/template`](https://pkg.go.dev/text/template) templates. Each is parsed and rendered once against sample values when the file loads, so a misspelled field fails then and not at the first message.

| Field | What it holds |
| --- | --- |
| `.Line` | The fixed line for a wake, or the end line in `end` |
| `.Wake` | The word of the wake, as in the line |
| `.Session` | The session id, without the provider's name |
| `.Identity` | The agent's name, in `http` doors |
| `.DedupeKey` | A key that is the same each time one wake is sent, in `http` doors |
| `.Context`, `.Reason` | A hook output's text |

Read fields one at a time, as `.Line`. Reading the whole data, as `{{.}}` or `$`, is refused. Inside `with` or `range`, read the data as `$.Line`.

| Function | What it does |
| --- | --- |
| `json` | Writes a value as a JSON string or number, quotes included: `{"text":{{json .Line}}}`. Put every value placed in JSON through it |
| `path` | Escapes a value for one URL path segment: `/sessions/{{path .Session}}` |
| `secret` | `{{secret "<name>"}}`, in an `http` header value only, first in its pipeline, with a name of 1 to 32 lowercase letters, digits and `_` |

Inside a JSON file, each quote of a template is written as `\"` and each backslash as `\\`.

## Extending a file

A file with `extends` inherits every key of that file but `detect`, so it is chosen only by name. A door it lists replaces the parent's door of the same name in place, and its other doors are added. Any other key it sets, `evidence`, `notes`, `output_limit`, `session`, `one_shot` or `hooks`, replaces the parent's whole, so `"one_shot": {}` drops an inherited one. The merged file is checked again, so a file that inherits `one_shot.args` needs a `session.process` too. Extending is one level only, and a file that extends an invalid or missing one is invalid itself.

To change one thing about a shipped tool, put a file of its name in your `providers` folder. To add a variant beside it, give the new file another name, extend the shipped one, and set `provider` in the client config of the machines that use it.

## The server's folder

The server reads the files in `PROVIDERS_DIR`, by default `/providers`, and keeps only their `http` doors. It does not resolve `extends`, so a file there holds its doors itself. Mount the folder read-only.

A header's `{{secret "<name>"}}` reads `SECRET_<NAME>`, the name upper-cased, from the server's environment, or the file that `SECRET_<NAME>_FILE` names. Secrets are read once at startup and are never logged.

The server skips a file when it has a mistake, when a secret it names cannot be read or holds a character a header cannot carry, or when one of its doors can serve an agent that a door of a file earlier by name serves. Two doors overlap when they match the same provider and either leaves `host` out or both name one host, so give each door a `host` when several serve one provider.

## If you come from version 1

Version 1 read the same files as YAML. A `<name>.yaml` in your `providers` folder is refused until you have written `<name>.json` and deleted it. The keys keep their names and places, with these changes:

| Version 1 | Version 2 |
| --- | --- |
| `layer` on a door | gone, since the transport says it |
| `hooks.guard` | gone, with the hook before each file write |
| `source.take_over`, `source.fork`, `take_over_every_start`, `session.process_shared` | gone. A session without a name is told which names it can come back to |
| `once` | gone |
| `.Seq` in a template | `.Wake` |
| | `source.goes_on`, `stdin.active` on `stop`, and `output_limit` are new |

A `stop` role without `stdin.active` and without `once_per_turn` holds no turn, so add the one that fits your tool.
