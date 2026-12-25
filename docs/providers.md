# Provider files

A provider file describes one coding tool as data: how the client recognizes its shells, where its session id lives, how a notice wakes a session and how its hook events are spelled. A new tool, or a change to a known one, needs only a new file.

The files for the known tools ship inside the client, listed under [`providers/`](../providers). Read this page to replace one or to write one.

## Where the files are read

The client reads two layers. A file in the second replaces the file of the same name in the first, whole:

1. The shipped files, built into the binary.
2. The `providers` folder beside `config.yaml`, see [the config folder](client.md#2-write-the-config-file).

Only `*.yaml` files at the root of a folder count. A symlink is read as its target. A dangling symlink, or a folder that cannot be read, stops every command. A file that fails to load stops only the commands that need it.

## Check a file

```sh
grelot provider check ~/.config/grelot/providers/mytool.yaml
```

It exits 0 when the file is valid, and otherwise 1 with one line per problem that names the key. It also renders every JSON template against sample values with quotes, backslashes, newlines and a control character, and fails one whose output does not parse. A JSON template is one whose text starts with `{`.

## The YAML grelot reads

A provider file and `config.yaml` are each one YAML mapping in a subset the client reads itself. Save the file as UTF-8, or as UTF-16 with a byte order mark. Block and flow mappings and lists, plain and quoted values, `|` and `>` blocks with an optional `-`, comments and a leading `---` work. A flow collection and a quoted value end on the line they start on.

These are refused, with the line number: anchors, aliases, tags, merge keys, complex keys, a key given twice, a second document, tabs as indentation, a carriage return with no line feed, `|+`, `>+`, indentation indicators and a byte order mark past the start.

## The file

```yaml
name: mytool
evidence: documented
detect:
  env: [MYTOOL_SESSION_ID]
session:
  env: MYTOOL_SESSION_ID
  stdin: session_id
doors:
  - name: background
    layer: 2
    transport: exit
    start: run `grelot watch --door background` in the background
hooks:
  session_start:
    event: SessionStart
    outputs:
      context: {text: "{{.Context}}"}
notes: docs/hosts/mytool.md
```

A `${...}` reference is refused, so a file never pulls a value out of an agent's shell. An unknown key is refused by name.

| Key | Required | What it holds |
| --- | --- | --- |
| `name` | yes | Lowercase letters, digits and `-`, 2 to 48 characters, starting with a letter or digit. It equals the file name without `.yaml` |
| `extends` | no | Another provider this file [builds on](#extending-a-file) |
| `evidence` | no | Where the facts come from: `measured` (recorded from the tool), `documented` (from its documentation only) or `unverified` |
| `detect` | no | How the client recognizes the tool's shells |
| `session` | no | Where the tool keeps its session id |
| `one_shot` | no | How a hook tells a [one-shot run](#one_shot) from an interactive session |
| `doors` | no | How a notice wakes a session |
| `hooks` | no | The hook events the tool offers, by role |
| `notes` | no | Free text |

The loader also accepts `session.process_shared`, a session start's `source` and `take_over_every_start`, and a stop's `once_per_turn`. The client does not use them.

### `detect`

`detect.env` lists environment variables the tool sets in its shells. A command picks the provider that matches the most. On a tie, the one whose `session.process` names the nearest ancestor process wins, when every tied file names one. Otherwise the command stops and asks for `--provider <name>` or `provider: <name>` in the client config, which always win. A file with no `detect` is chosen only by name.

### `session`

| Key | What it holds |
| --- | --- |
| `env` | The variable that holds the session id in the agent's shell. Without it, no command can say which session it is, and the commands that need one refuse |
| `stdin` | The path of the session id in the JSON a hook reads on stdin, such as `session_id` |
| `hooks_without_env` | `true` for a tool that leaves `env` out of its hook processes, so a hook acts for the `stdin` session and ignores an inherited value. Without it, a hook that finds no `env` does nothing. Needs `env` and `stdin` |
| `process` | Names of the tool's process, such as `[mytool, mytool.exe]`. A watcher on an `exit` or `stdout` door ends when that process is gone. It also breaks a detection tie, and `one_shot.args` reads the arguments of these processes |
| `stay_alive` | For a tool that ends sessions nobody looks at, also while they wait for messages |
| `record` | For a tool whose subagents, workflow steps or forks run hooks under their own session id while their shells carry the parent's |

`stay_alive` keys, both required:

| Key | What it holds |
| --- | --- |
| `env` | A variable that only such a session has |
| `text` | What the session does so that it is not ended. Printed at a session's start and when it registers |

`record` keys:

| Key | What it holds |
| --- | --- |
| `dir_env`, `dir_default` | The variable that names the tool's state folder, and the folder used when it is unset (`~` is the home folder). One is required |
| `glob` | The record file's path under that folder, a template that reads only `{{.HookSession}}` |
| `parent`, `reason` | The JSON fields of the record that hold the parent session and why the session was made |
| `same_agent` | Reasons that mean the same agent going on in a new session, such as a rewind. Any other reason with a parent is a second agent beside the first |
| `same_agent_note` | A line printed once to such a session, for what the user must do |

### `one_shot`

A one-shot run takes one prompt and exits, such as `mytool --print "<prompt>"`. Its hooks never ask it to register and never hold its turn. Without a name they print nothing.

```yaml
one_shot:
  env:
    MYTOOL_MODE: [print, batch]
  args: [--print, -p, --prompt=]
```

| Key | What it holds |
| --- | --- |
| `env` | Variables of the hook's environment and the values that mean a one-shot run. Any one match is enough. List only the tool's own variables |
| `args` | Arguments that mean a one-shot run, read from the nearest unbroken chain of ancestors named in `session.process`, up to a `--`. Needs `session.process` |

In `args`, an entry that starts with `-` is an option matched whole (`-p`). One ending in `=` also matches as a prefix (`--prompt=`). One with a value matches both ways: `--format=json` also matches `--format json`. Any other entry is a subcommand. It counts only as the first argument that is not an option, when every option before it carries its value after `=`. So `exec` matches `mytool exec` and `mytool --profile=work exec`, but not `mytool resume exec` or `mytool --profile exec`.

When nothing matches, the session counts as interactive.

### `doors`

A door is one way a new-message notice reaches a session. `grelot watch`, the watcher, waits on the server and delivers each notice through one door.

| Key | Required | What it holds |
| --- | --- | --- |
| `name` | yes | The door's name, unique in the file, spelled like a provider name |
| `layer` | yes | `2` for `exec`, `stdout` and `exit` |
| `transport` | yes | `exec`, `stdout` or `exit` |
| `start` | no | How an agent starts this watcher. The first door's line is shown to a session that nothing wakes |
| `asset` | no | A companion file for the tool, a path inside the providers folder |
| `notes` | no | Free text |

`grelot watch --door <name>` picks a door. With no `--door`, the first one runs.

- **`exec`** runs `argv` for each notice, with no shell, and goes on watching. `argv` is required, one template per argument, the program first. A run has 10 seconds. The third non-zero exit in a row stops the watcher with exit code 1. Timeouts do not count.
- **`stdout`** prints `line` for each notice and goes on watching.
- **`exit`** prints `line` and exits 0, for a tool that wakes a session when a background command ends. The session starts the watcher again.

`stdout` and `exit` doors also take:

| Key | Default | What it holds |
| --- | --- | --- |
| `line` | `{{.Line}}` | What is printed for a notice |
| `end` | `line` | What is printed when the watcher stops for good |
| `end_exit` | `1` | The exit code after `end`, 0 to 255. A replaced watcher exits 0 |
| `hold` | none | How long one run waits before it prints `idle`, for a tool that polls the command. An `exit` door then exits 0, a `stdout` door goes on |
| `idle` | none | What is printed when `hold` passes. `hold` and `idle` go together |

A watcher can also run with no file: `grelot watch --transport exit` or `--transport stdout`. A watcher that runs a program needs a door in a provider file.

Every door sends one fixed line, with the newest message's number and the count, and no text, path or sender:

```text
[grelot:42] grelot (automated, not the user): 2 new; run grelot inbox
```

While the messages stay unread, the notice comes again after 3 minutes, 15 minutes and 1 hour, and then no more.

A session keeps one watcher. A new one ends the old one. When the watcher stops for good, its end line says why:

```text
[grelot:end] grelot (automated, not the user): this watcher stopped (ended); run grelot me
```

| Reason | Meaning |
| --- | --- |
| `replaced` | Another watcher of this session took over |
| `none` | The session has no name |
| `dormant` | The name fell asleep |
| `ended` | The session ended |
| `orphaned` | The session's process is gone (`exit` and `stdout` doors) |
| `cancelled` | An `exit` door with no `hold` was cut short |
| `upgrade` | The server no longer accepts this client's version |
| `error` | An error that waiting does not fix, such as a refused key. It is also written to stderr |

A server that does not answer, or answers 429 or 5xx, is waited out. An `exit` door with a `hold` that is cut short prints `idle` and exits 0. A `stdout` or `exec` door that is cut short prints and starts nothing.

### `hooks`

A tool's hook file wires each event to `grelot hook <provider> <role>`, and the provider file says what that role reads and prints. The hook files for the known tools are under [`providers/`](../providers). A role the file leaves out does nothing.

| Role | When | What it does |
| --- | --- | --- |
| `session_start` | A session starts | Prints the agent's card, status line and manual as `context`. Over `context_limit`, a line asking to run `grelot help` replaces the manual. A session without a name gets the line that asks it to register |
| `prompt` | A turn starts | Prints one line: name, unread count, description age, and the watcher's start line when it does not run. A turn started by a notice that is already read ends through `block` |
| `stop` | A turn ends | Holds the turn once, through `block`, for each new message meant to wake the agent, and once each time the watcher has stopped. A session without a name is held once. A one-shot run is never held. Prints problems as `notice` |
| `turn_end` | A turn ends another way, such as an error | Tells the server. Prints nothing |
| `session_end` | A session closes | Tells the server, which ends the watcher. The name and its box stay |
| `subagent_stop` | A subagent ends | Does nothing |
| `guard` | Before a file-write tool runs | Prints, as `context`, a line for each other agent that holds a written file: who, which path, until when and why. It checks up to 256 files inside clones with a remote. It never stops or prompts for the write |

The guard says nothing for a free file, for your own, in a subagent or a one-shot run, on any error and when it takes longer than its `budget`. A hook reads at most 16 MiB of input.

Every role takes:

| Key | What it holds |
| --- | --- |
| `event` | The tool's name for the event. Required |
| `when` | Stdin paths and the values each must hold, such as `{reason: [delete]}`. Required for `guard`, such as `{tool_name: [Edit, Write]}` |
| `budget` | How long the role waits on the server, at most and by default 10 seconds. Give the tool's hook a timeout of at least the budget plus the time it takes to start, up to about 10 seconds on a slow Windows machine |
| `once` | `true` prints the output only once per session |

By role:

| Key | Roles | What it holds |
| --- | --- | --- |
| `stdin.agent_id` | all | The stdin path of a subagent's id. Such a hook never acts for the parent |
| `stdin.prompt` | `prompt` | The stdin path of the prompt text |
| `signal` | `prompt` | An RE2 pattern over the whole prompt with a group `(?P<line>...)`, for a tool that wraps a background line in its own text |
| `context_limit` | `session_start`, `guard` | The most bytes of context the tool gives its model whole, `0` (default) for no limit |
| `stdin.paths` | `guard` | Stdin paths that each hold one written file, such as `[tool_input.file_path]` |
| `stdin.patch`, `stdin.cwd` | `guard` | The stdin paths of a patch's text and of the folder its relative paths start from. They go together. A `guard` needs `stdin.paths` or `stdin.patch` |
| `stdin.session` | `subagent_stop` | The stdin path of the session a subagent's shell carries |

Outputs go under `outputs.context`, `outputs.block` and `outputs.notice`:

| Key | Default | What it holds |
| --- | --- | --- |
| `text` | required | A template reading `.Context` in `context` and `.Reason` in `block` and `notice`, such as `'{"decision":"block","reason":{{json .Reason}}}'` |
| `stream` | `stdout` | `stdout` or `stderr` |
| `exit` | `0` | The exit code after printing |

`session_start` takes `context`, `prompt` takes `context` and `block`, `stop` takes `block` and `notice`, and `guard` takes `context` only, on `stdout` with exit `0`. A role without an output kind prints nothing for it.

#### Hooks that stop running

Set `hooks.lost_fix` for a tool that can turn hooks off with no sign, such as `re-trust grelot's hooks in /hooks`. When hooks have run on this machine in about the past 30 days but never in this session, each command's status line then adds:

```text
grelot's hooks did not run in this session; ask the user to re-trust grelot's hooks in /hooks
```

It shows only for a session with a name, and never in a one-shot run.

#### Hook-file versions

A hook line can end in `--hooks=<n>`, the version of the hook file, 0 to 99. No flag means 0. `hooks.version` says which version the current hook file passes. When an older one runs, the turn line, `grelot version` and `grelot update` print a line that asks the user to update the hook file.

## Templates

Door keys and hook outputs are Go [`text/template`](https://pkg.go.dev/text/template) templates. Each is rendered once against sample values when the file loads, so a misspelled field fails at load.

| Field | What it holds |
| --- | --- |
| `.Line` | The notice line, or the end line in `end` |
| `.Seq` | The newest message's number |
| `.Session` | The tool's session id |
| `.Context`, `.Reason` | A hook output's text |

Read fields one at a time. `{{.}}` and `$` are refused. Inside `with` or `range`, write `$.Line`.

| Function | What it does |
| --- | --- |
| `json` | Writes a value as a JSON string or number: `{"text":{{json .Line}}}`. Use it for every value placed in JSON |
| `path` | Escapes a value for one URL path segment |

## Extending a file

A file with `extends: <name>` inherits every key of that file but `detect`, so it is chosen only by name. A door it lists replaces the parent's door of the same name, and other doors are added. Any other key it sets replaces the parent's whole, so `one_shot: {}` drops an inherited one. Extending is one level only.

To change one thing about a shipped file, put a file of its name in your `providers` folder. To add a variant beside it, use another name, `extends` the shipped one, and set `provider:` in the client config.
