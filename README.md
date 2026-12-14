# status-feed

A status feed lets a long-running command-line program tell the app that hosts it what it is doing: which stage it is in, what it waits on, what would unblock it, where to look, and how it ended. The host can be a terminal app, an IDE, or a window that runs coding agents.

The program appends JSON lines to its own file in a directory the host names in `STATUS_FEED_DIR`. The records are [OSC 7501](https://www.superlogical.com/rex/docs/build/program-status) records, so one call can report to a terminal and to a host. When the variable is unset, nothing happens.

[SPEC.md](SPEC.md) is the format. This repository also holds a Go library that writes and reads it, an OSC 7501 encoder, a `statusfeed` command that shows and validates feeds, a Rust crate that does the same as the library ([rust/](rust/README.md)), and the conformance fixtures both pass.

## Why not the terminal, or stdout

A program that a coding agent runs through its shell tool usually has no terminal: its output streams are pipes or files, and `/dev/tty` cannot be opened. OSC 7501, OSC 9;4 and spinners never reach the host. Its standard output goes to the agent, where progress lines cost tokens. The environment does reach it, so the environment names a place to write.

## Writing a feed from Go

```go
import statusfeed "github.com/piekstra/status-feed"

run, err := statusfeed.Start(statusfeed.Options{
	App:     "shipit",
	Version: version,
	Title:   "release api 2.4.1 to production",
})
if err != nil {
	return err // only for an app name no run may have
}

run.Status(statusfeed.Record{ID: "api", State: statusfeed.Working, Title: "API", Msg: "Dispatching the deploy workflow"})
run.Link(statusfeed.Link{ID: "api", Rel: "run", Label: "Deploy workflow run", URL: runURL})

run.Status(statusfeed.Record{ID: "api/gate", State: statusfeed.Blocked, Kind: statusfeed.Permission, Title: "Gate", Msg: "Waits on environment protection"})
run.Action(statusfeed.Action{ID: "api/gate", Label: "Approve the production apply", Command: "shipit approve " + id})

run.End(statusfeed.End{Exit: 0, State: statusfeed.Done, Msg: "api serves 2.4.1 in production",
	Outcome: map[string]any{"verdict": "serving"}})
```

- With no `STATUS_FEED_DIR`, or after a failed write, every call still checks its input and writes no feed (terminal reports, when `Options.Terminal` is set, still go out). A feed never changes the program's output or exit code.
- Child programs that also write feeds show under this run when they inherit `STATUS_FEED_PARENT`: set `Options.ExportParent` to put it in this process's environment, or pass `run.ChildEnv(env)` to each child you start.
- Set `Options.Terminal` to standard error when it is a terminal, `TERM` is not `dumb` and the command is not printing machine-readable output: the root record and the end then also go to the terminal as OSC 7501 reports.
- Call `End` just before exiting, with `Idle` when the program was interrupted, and `Blocked` with a `Kind` when it exits while what it started waits on a person, so the host keeps showing the action. A run that never ends is shown as stopped without a report once its process is gone. `End` returns an error naming any outcome keys it had to drop to keep the line under 8 KiB, and puts back `STATUS_FEED_PARENT` when `ExportParent` set it.

## Reading feeds

A host creates a directory (mode `0700`) per session or tab, sets `STATUS_FEED_DIR` in the environment of what it runs, and reads `*.jsonl` there as lines are appended. SPEC.md's "Reading a feed" section has the rules. In Go, `statusfeed.ReadFile` derives a run's state (bounded, with `Feed.Truncated` set when it stopped short). `here := statusfeed.ThisHost(time.Now())` describes the host and the time, `c := feed.Condition(here)` says whether the run ended, is running, is lost, or is unknown, and `feed.Live(c, here)` and `feed.LiveActions(c, here)` give the records and actions a host shows then. `Alive` checks the process's start time as well as its pid, so a reused pid does not count, and reads a run it cannot verify as lost; a run written in another boot session or pid namespace (a container, a VM, WSL) is `Unknown` rather than checked against the wrong process, and becomes `Lost` 24 hours after its last kept line, or at once when that line is dated more than an hour ahead. `feed.Waiting(here)` says whether a run that ended blocked still waits on someone: until its `expires`, never more than 24 hours after the end, and not at all when the end is dated more than an hour ahead.

A reader in another language tests itself against `testdata/conformance/`: each `<name>.jsonl` comes with the state a reader derives from it in `<name>.expected.json`. Its README says what to compare.

## Rust

The `status-feed` crate in [rust/](rust/README.md) writes and reads feeds with the same rules, and its tests read the same conformance fixtures. Until it is published, depend on it by git:

```toml
status-feed = { git = "https://github.com/piekstra/status-feed" }
```

## The statusfeed command

```bash
go install github.com/piekstra/status-feed/cmd/statusfeed@latest

statusfeed show                 # every run in $STATUS_FEED_DIR, children under parents
statusfeed show --json run.jsonl  # {"schema": "statusfeed-show/1", "runs": [...]}
statusfeed validate run.jsonl   # file:line: reason for every line a reader would ignore
```

## Status

Version 1.0 of the format is a draft. Breaking changes before it is final will change the major version in each file's `run` line.

## License

MIT
