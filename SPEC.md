# Status Feed

Version 1.0, draft.

A status feed is how a long-running command-line program tells the application that hosts it (a terminal app, an IDE, a window that runs coding agents) what it is doing: which stage it is in, what it waits on, what would unblock it, where to look, and how it ended.

The program appends one JSON object per line to its own file in a directory the host names in the environment. The records mean what [OSC 7501](https://www.superlogical.com/rex/docs/build/program-status) records mean, so a program can report the same state to a terminal and to a host.

The key words MUST, MUST NOT, SHOULD, SHOULD NOT and MAY are used as in RFC 2119.

## Why a file

OSC 7501 and OSC 9;4 travel through a pseudo-terminal. A program run by a coding agent's shell tool usually has none: its standard streams are pipes or files, and opening `/dev/tty` fails. Its standard output goes into the agent's context, where progress lines cost tokens and mean nothing. The environment does reach it, so the environment names the channel, and the channel is a file:

- It needs no reader to be running. A host can restart, or start after the program, and still read the whole run.
- One file per run means one writer per file: no interleaving and no locking.
- A person or an agent can read it with ordinary tools.

## Environment

`STATUS_FEED_DIR`
: An absolute path to a directory the host created. A writer MUST treat an unset or empty value, a relative path, or a path that is not an existing directory as "no feed" and write nothing. A writer MUST NOT create the directory.

`STATUS_FEED_PARENT`
: The run id of the run that started this process, if any. A writer that starts a run SHOULD set it to its own run id in the environment of the child processes it starts after the run begins, so the host can show a child run under its parent.

A host sets `STATUS_FEED_DIR` in the environment of the processes it hosts. It SHOULD give each session, window or tab that it shows separately its own directory.

A program that finds no feed carries on unchanged: it MUST NOT print anything about it, change its output, or change its exit code. A failed write, at any point, ends the feed for that run silently.

## Files

- Each run writes one file, `<run>.jsonl`, directly in `STATUS_FEED_DIR`.
- `<run>` is the run id: 1 to 64 characters from `[A-Za-z0-9_.-]`, not starting with `.`. It MUST be unique in the directory. The RECOMMENDED form is `<UTC time as YYYYMMDDThhmmssZ>-<app>-<pid>-<4 or more random hex digits>` with each `+` in `<app>` replaced by `_`, which sorts by start time.
- The writer creates the file with exclusive create (`O_CREAT|O_EXCL`), mode `0600`, and opens it for appending. If the name exists, it picks another id.
- Only the process that created the file writes to it. A writer never truncates, renames or deletes a feed file.
- Each line is one UTF-8 JSON object followed by one line feed (`\n`), written with a single `write` call. JSON encoding keeps line feeds out of the object.
- A line is at most 8192 bytes, line feed included.
- A file stays under 16 MiB, so a reader that bounds what it reads still reaches the end line. A writer writes a report that keeps its record's state and kind at most once a second, holding the latest one and writing it when its second is up, whether or not another report follows, and before the end line, so a held report reaches the file within a second; a new record or a change of state or kind goes in at once. Past 15 MiB it writes only new records, changes of state or kind, actions and the end. It keeps the last 8192 bytes for the end line. It also keeps to what a reader keeps: at most 256 records at once, 256 links, 256 actions and 1024 notes, skipping more, so a conforming feed is never cut short by a reader.

## Lines

Every line has:

| Key | Value |
|---|---|
| `type` | `run`, `status`, `link`, `action`, `note` or `end` |
| `t` | When it was written, as an RFC 3339 time. Writers write UTC with milliseconds, such as `2026-12-14T15:02:03.120Z`; readers accept any RFC 3339 time |

A key whose value is `null` or an empty string counts as absent: `"id":""` is the root record, and a required key with either value is missing. A line in which any object has the same key twice breaks the rules.

The first line is a `run` line. The last line of a run that ended normally is an `end` line. Lines are in the order they were written.

### Strings

Every string value of a key this spec defines, in every type (`origin` and `outcome` values included), is UTF-8 with:

- no control characters, U+0000 to U+001F and U+007F to U+009F, except that `detail` may contain line feeds and tabs;
- no bidirectional embedding, override or isolate controls, U+202A to U+202E and U+2066 to U+2069, which can make text display differently from its bytes.

`command` and `url` also contain no invisible format characters at all (Unicode category Cf, such as U+200B), so what a person reads is what runs or opens.

A reader ignores a line with such a string that breaks these rules, and ignores the whole file when it is the `run` line. Keys this spec does not define are not checked, since a reader ignores them. A writer cleans the text fields (`title`, `msg`, `label`, `unit`, `detail`, a note's `file`, and the run's `version` and `origin` values): it replaces each control character with a space (except a `detail`'s line feeds and tabs), drops bidirectional controls, collapses runs of whitespace to one space in the one-line fields (a `detail` keeps its spacing), trims the ends, and cuts text over its limit at a character boundary so it ends with `…` within the limit. It refuses a `command` or `url` that breaks the rules rather than changing it.

A host renders every string as text, never as markup, and SHOULD show any remaining invisible format characters visibly or drop them.

### Record ids

A record id is one or more segments of 1 to 32 characters from `[A-Za-z0-9_.+-]`, joined by `/`, at most 128 bytes and 8 segments in all. `api/gate` is a child of `api`, which is a child of the root. An absent id means the root record. This is the OSC 7501 id grammar.

### `run`

The first line of every feed.

| Key | Required | Value |
|---|---|---|
| `feed` | yes | The spec version the file follows, `"MAJOR.MINOR"` in decimal digits: `"1.0"` for this one |
| `run` | yes | The run id, equal to the file name without `.jsonl` |
| `app` | yes | The program, `[A-Za-z0-9_.+-]{1,32}`, as installed (`terraform`, `shipit`). The same as OSC 7501's `app` |
| `version` | no | The program's version, at most 64 bytes |
| `title` | no | What this run does, for a person, at most 192 bytes |
| `pid` | yes | The writer's process id |
| `boot` | no | A fingerprint of the writer's boot session (macOS `kern.bootsessionuuid`, Linux `/proc/sys/kernel/random/boot_id`): 16 hex digits of a one-way hash, at most 64 bytes |
| `pidns` | no | On Linux, a fingerprint of the writer's pid namespace (the target of `/proc/self/ns/pid`), the same way |
| `parent` | no | The value of `STATUS_FEED_PARENT` when the run began; a run id |
| `origin` | no | An object holding the values of these environment variables when set, keyed by name: `TRACEPARENT`, `CLAUDE_CODE_SESSION_ID`, `CODEX_THREAD_ID`, `CODEX_TOOL_CALL_ID`. Each value at most 256 bytes. Keys match `[A-Z][A-Z0-9_]{0,63}`, so a later minor version can add names. A host uses them to tie the run to an agent's session or tool call |

```json
{"type":"run","t":"2026-12-14T15:02:03.120Z","feed":"1.0","run":"20261214T150203Z-shipit-48211-a1b2","app":"shipit","version":"1.42.0","title":"release api 2.4.1 to production","pid":48211}
```

### `status`

One OSC 7501 record.

| Key | Required | Value |
|---|---|---|
| `id` | no | The record id; absent for the root record |
| `state` | yes | `idle`, `working`, `blocked`, `done`, `error` or `clear` |
| `kind` | no | With `blocked` only: `permission`, `question` or `auth` |
| `progress` | no | With `working` or `blocked` only: an integer from 0 to 100. Absent means not known |
| `done`, `total` | no | With `working` or `blocked` only, both or neither: integers with `0 <= done <= total` and `total > 0`, such as 3 of 5 tasks |
| `unit` | no | With `done` and `total` only: what they count, at most 32 bytes |
| `title` | no | A short label for the record, at most 192 bytes |
| `msg` | no | What the record is doing now, one line, at most 2048 bytes |

The states mean what they mean in OSC 7501: `working` is under way, `blocked` waits on something `kind` names (a person's approval, an answer, a login), `done` finished and its result is not yet seen, `error` failed and stopped, `idle` stopped without finishing (interrupted or canceled).

Each `status` line replaces the record with its id completely: a key it leaves out is gone, so a writer repeats `title` every time. `clear` takes only `id`. It removes that record and every record beneath it, with their links and actions; without an id it removes every record of the run.

When `progress` is absent and `done` and `total` are present, a host MAY show `done` of `total` and MAY derive a percentage from them.

```json
{"type":"status","t":"2026-12-14T15:03:41.700Z","id":"api/gate","state":"blocked","kind":"permission","title":"Gate","msg":"Apply waits on environment protection"}
```

### `link`

A place to look: the workflow run, a dashboard, a pull request.

| Key | Required | Value |
|---|---|---|
| `id` | no | The record the link belongs to; absent for the root record, which stands for the run as a whole |
| `rel` | no | What kind of place, `[a-z0-9_-]{1,32}`. Suggested: `run`, `record`, `log`, `dashboard`, `pr`, `ticket`, `docs` |
| `label` | yes | What a person would click, at most 192 bytes |
| `url` | yes | An absolute `https` or `http` URL, at most 2048 bytes |

Links add up. A link with the same `id` and `rel` as an earlier one replaces it. A link without `rel` replaces an earlier one with the same `id` and `label` that also has no `rel`.

### `action`

What would unblock a blocked record.

| Key | Required | Value |
|---|---|---|
| `id` | no | The record it unblocks; absent for the root record |
| `label` | yes | The action in a few words, at most 192 bytes |
| `command` | one of these | A command the user may run exactly as shown, at most 2048 bytes (see Strings). Writers do not change it |
| `url` | one of these | An absolute `https` or `http` URL where the user acts |

An action applies while its record is `blocked`. A later action for the same id replaces the earlier one. A host SHOULD show an action only while its record is blocked, and MUST NOT run its command or open its URL unless the user asks it to.

### `note`

A milestone or a diagnostic. Notes are few; the program's own output stays the log.

| Key | Required | Value |
|---|---|---|
| `id` | no | The record it is about |
| `level` | yes | `info`, `warn` or `error` |
| `msg` | yes | The note in one line, at most 2048 bytes |
| `detail` | no | More, at most 4096 bytes; may contain line feeds and tabs |
| `file` | no | A file it refers to, at most 1024 bytes |
| `line` | no | A line in that file, an integer from 1 |

### `end`

The last line of a run that ended normally.

| Key | Required | Value |
|---|---|---|
| `exit` | yes | The process's exit code |
| `state` | yes | `done` when the run did what it was asked, `error` when it failed, `idle` when it was interrupted or canceled, `blocked` when it exits while the work it started waits on a person (a deploy waiting on an approval) |
| `kind` | no | With `blocked` only: `permission`, `question` or `auth` |
| `expires` | no | With `blocked` only: an RFC 3339 time after which the wait is no longer shown as live |
| `msg` | yes | The outcome in one line, at most 2048 bytes |
| `outcome` | no | At most 32 keys from `[a-z0-9_]{1,32}`, each a string of at most 256 bytes, a finite number or a boolean: stable facts a host or program can act on, such as a verdict or the id of what was made |

Nothing follows an `end` line.

## Reading a feed

A host:

- Reads lines as they are appended, and leaves a last line that has no line feed yet until it does.
- Ignores the whole file when its first line is not a valid `run` line, its `feed` major version is one it does not know, or its `run` id is not the file's name without `.jsonl`.
- Ignores any other line that is not a JSON object, lacks `type` or `t`, or breaks a rule above, and keeps reading.
- Ignores types and keys it does not know: a newer minor version may add them.
- Ignores, as lines that break the rules, every line after an `end` line whatever its type, and every `run` line but the first.
- Reduces the lines in order: `status` replaces or clears records, `link` and `action` add or replace, `note` appends, `end` ends.

A run is in one of four conditions:

1. **Ended**, when it has an `end` line. Its state is the `end` line's.
2. **Running**, when it has no `end` line and a process with its `pid` is alive and started no later than the `run` line's `t`, and that `t` is not more than an hour ahead of the host's clock (a later one would let any older process with the pid pass). The root record, when there is one, says what it is doing.
3. **Unknown**, when it has no `end` line and its `boot` or `pidns` is not the host's own (it runs in a container, a virtual machine or WSL), or the host cannot read its own: its `pid` names another process here. A host shows it as running, marked as not verifiable, until 24 hours after its last line that the reader kept, when it reads as lost; a last line dated more than an hour ahead of the host's clock makes it lost at once, since such times cannot bound it: nothing here can tell such a run is still going, and a reboot gives every earlier run a boot session that is not the host's.
4. **Lost**, otherwise: it stopped without reporting (killed, crashed). A host says so and MUST NOT show its `working` or `blocked` records as live.

Once a run is ended or lost, its `working` and `blocked` records are no longer live, as a terminal drops them when a program exits; its `done` and `error` records stay. A run that ended `blocked` is the exception: its `blocked` records and their actions stay live, since the program exited but what it started waits on a person. A host shows them as waiting with nothing watching until the end's `expires` or 24 hours after the end, whichever is sooner, since `expires` comes from the writer, and not at all when the end line is dated more than an hour ahead of the host's clock, and MAY drop them sooner when a later run with the same `app` reports the same record id or the user dismisses them. Writers never change a finished file, so a host keeps dismissals itself.

A host checks liveness with the process's start time as well as its pid, since a pid is reused once its process exits; when it cannot read the start time, it reads the run as lost. The Go package's `Alive` does this on macOS, Linux and Windows.

A run whose `parent` names another run in the same directory belongs under that run.

The host owns the directory and decides how long files stay. A host SHOULD remove the files of runs that ended or were lost after a period of its choosing, and its directory when the session or tab it made it for goes away.

A host MAY bound what it reads of one file, since a feed can grow without end. The reference reader reads at most 16 MiB of a file and keeps at most 256 records, 256 links, 256 actions, 1024 notes and 1024 ignored lines, the same counts writers keep to, and says when it stopped short; a conforming feed never makes it stop short.

## Security

- The host creates the directory with mode `0700`; writers create files with mode `0600`.
- A host opens feed files without following symbolic links, without blocking, and only when they are regular files its user owns. (The reference library checks the owner on Unix-like systems only.) Anyone who can write in the directory chooses file names, so a host escapes them before printing them.
- Writers MUST NOT put secrets, credentials, tokens or personal data in any field, including a command in an `action`.
- `boot` and `pidns` are one-way fingerprints, used only to decide whether a pid can be checked here; a host does not send them off the machine, and they go with the feed file.
- `origin` copies the listed environment variables into the feed on purpose: they are correlation ids that let a host tie a run to a session or tool call, not credentials. They live as long as the host keeps the file.
- A feed's writer may be a sandboxed program, and a host shows its `command` to a person who may run it outside the sandbox. The string rules keep what is displayed and what is copied the same; a host SHOULD still say which run asks for it.
- A feed is untrusted input. A host renders text as text, opens only `https` and `http` URLs, and never runs a command on its own.

## Versioning

`feed` is `"MAJOR.MINOR"`. A minor version adds optional keys or types, which readers of an earlier minor version ignore. A major version changes something a reader relies on; readers ignore files of a major version they do not know.

## Relationship to OSC 7501

The `status` line is an OSC 7501 record (revision 0.4) in JSON: the same states, kinds, id grammar, replace and clear rules, and text limits. The feed adds what a host needs and a terminal does not: run identity and time, links, actions, notes, the end of a run, and runs nested across processes.

A writer whose standard error is a terminal MAY also send OSC 7501 reports there. The reference library sends only the root record and the end, so a terminal's record list is not filled with finished child records.

## Conformance

`testdata/conformance/` holds feeds and the state a reader derives from each (`<name>.jsonl` and `<name>.expected.json`): records, links, actions, notes, the end, and which lines were ignored. A reader in any language can test itself against them; [testdata/conformance/README.md](testdata/conformance/README.md) describes the expected state and what to compare. They cover the lines of a file, not the file itself, so liveness, the file-name rule and the rules for opening files (symbolic links, non-regular files, other users' files) are not part of them; the Go package's tests cover those.
