# Conformance fixtures

Each `<name>.jsonl` is a feed. Its name says what it tests, so it is exempt from the rule that a file is named after its run id: read the fixtures from their contents. The fixtures cover a file's lines only; the file-name rule and the rules for opening files are tested in the Go package (`writer_test.go`, `reader_unix_test.go`). `<name>.expected.json` is the state a reader derives from it under [SPEC.md](../../SPEC.md)'s "Reading a feed" rules, without liveness, which depends on processes.

## The expected state

A file a reader ignores whole (its first line is not a valid `run` line, or names an unknown major version) expects one key:

```json
{"not_feed": true}
```

Any other file expects:

| Key | Value |
|---|---|
| `run` | The `run` line's keys |
| `records` | The records left after every `status` line, sorted by `id` in byte order, the root record (no `id`) first. Each is the record's last `status` line |
| `links` | Links in the order each was first added; a replacing link takes the place of the one it replaces |
| `actions` | The latest action per `id`, in the order each `id` first had one |
| `notes` | Notes in line order |
| `end` | The `end` line, or `null` |
| `ignored` | Every line ignored for breaking a rule: `{"line": <1-based>}`, in line order. Lines of unknown types are not listed, except after an `end`, where every line is listed; a `run` line after the first is always listed |
| `partial` | `true` when the last line had no line feed and was left unread; absent otherwise |
| `truncated` | `true` when a reader stopped short of a large file; absent otherwise, and in every fixture, since the bounds are each reader's own |

Only keys SPEC.md defines appear, and never `type`: a key it does not define is dropped, from `run` and every entry. Optional keys a line did not carry, or carried as `null` or an empty string, are absent. `t` stays on every entry as written.

## What to compare

Compare everything. Why a line or file was ignored is each reader's own wording, so the fixtures hold only which ones were (`statusfeed validate` prints this library's reasons). A reader passes when it ignores the same lines and the same files, and derives the same records, links, actions, notes and end.

## Changing them

`go test -run TestConformance -update` rewrites every `.expected.json` from the Go reader. Rewording a message never changes them, so a diff here is always a change to what every reader must do: review it against SPEC.md before committing.
