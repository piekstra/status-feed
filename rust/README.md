# status-feed (Rust)

Writes and reads [status feeds](../SPEC.md): one JSON-lines file per run of a command-line program, in a directory its host names with `STATUS_FEED_DIR`, carrying OSC 7501 records plus links, actions, notes and the run's end. It is the Rust counterpart of the Go package at the root of this repository, and passes the same conformance fixtures.

```rust
use status_feed::{Action, End, Kind, Options, Record, Run, State};

let run = Run::start(Options::new("shipit").title("release api 2.4.1 to production"))?;
run.status(Record::new(State::Working).msg("Dispatching the deploy workflow")).ok();
run.status(Record::new(State::Blocked).id("api/gate").kind(Kind::Permission).msg("Waits on environment protection")).ok();
run.action(Action::command("Approve the production apply", "shipit approve 11f72f").id("api/gate")).ok();
run.end(End::new(0, State::Done, "api serves 2.4.1 in production").outcome("verdict", "serving")).ok();
```

- With no `STATUS_FEED_DIR`, or after a failed write, every call still checks its input and writes no feed; terminal reports (`Options::terminal`) still go out.
- A child process shows under this run when it inherits `STATUS_FEED_PARENT`: `if let Some((k, v)) = run.child_env() { cmd.env(k, v); }`. Unlike the Go package, the crate never changes the process environment itself.
- A report that keeps its record's state and kind is written at most once a second; the latest waits and goes in when its second is up, written by a timer thread if no other call comes, and before the end line or when the run is dropped. When no thread can start, the next held report tries again. Past 15 MiB only new records, changes of state or kind, actions and the end are written, and the last 8 KiB stay free for the end line, so the file never outgrows what a reader reads.
- `End::new(0, State::Blocked, msg).kind(Kind::Permission).expires(t)` ends a run whose work still waits on a person, so a host keeps showing its action until `expires`, never more than 24 hours after the end.
- Methods return `Error::Invalid` for input no feed may hold (nothing was written), whose `rule()` names the field whose value broke a rule, and `Error::Truncated` for a line that was shortened or skipped. Its `cause` says why: `Shortened` to fit 8 KiB (an end lists the outcome keys it dropped), `TooLong` to fit even shortened, `Budget` past the file's byte budget, or `Limit` past what a reader keeps (256 records at once, 256 links, 256 actions and 1024 notes). `run.err()` returns the last of these, or `Error::Io` for a write that failed and ended the feed, which no method returns; it reads "statusfeed: writing the feed failed". `osc7501::encode` returns the same `Invalid` type. A `Rule` names the field, or part of a line, whose value broke a rule: `Rule::FeedVersion` for a feed version this reader cannot read, `Rule::RunId`, `Rule::Pid`, `Rule::Title`, `Rule::Msg` and so on, and for a clear with more than an id, the field it may not hold. The error, cause and condition enums and `Options` are `#[non_exhaustive]`, so a later variant or option is not a breaking change.

A host reads each file with `read_file`, which opens only regular files without following links (on Unix-like systems, only its own user's files, without blocking; on Windows, without following reparse points), checks the file is named after its run, and bounds what it keeps (`truncated` says when it stopped short). A failure comes back as a `ReadError`; `ReadError::Io` reads only "statusfeed: reading the feed failed". `feed.condition(&Here::this_host(Utc::now()))` says whether the run ended, runs, was lost, or is `Unknown`: written in another boot session or pid namespace, so its pid cannot be checked here, and lost 24 hours after the last line the reader kept, or at once when that line is dated more than an hour ahead of `here.now`. `alive` compares the process start time as well as its pid on macOS, Linux and Windows, so a reused pid does not count. `feed.live(c, &here)`, `feed.live_actions(c, &here)` and `feed.waiting(&here)` give what a host shows at `here.now`; an end dated more than an hour ahead keeps no wait live. A `Here` with no `alive` uses the crate's `alive`, and one with no `now` judges at the current time; `Here::at(t)` judges at `t`. A run line dated more than an hour ahead of `now` reads as lost on this host too, since its pid would pass the start-time check for any older process.

The run line's `boot` and `pidns` are the same one-way fingerprints the Go package writes, so a host reading feeds from either agrees on which runs it can check.

`cargo run --example demo` writes a short feed into `$STATUS_FEED_DIR`, and `cargo run --example check -- <dir>` reads every feed in a directory and fails on any line it would ignore or on a host identity that is not this host's, exiting 0, 1 or 2 as `statusfeed` does. `cargo run --example walkthrough` runs the writer and the host-side reader end to end and fails when a step shows something else.

Every error message starts with `statusfeed:`, as the Go package's do. An error with an underlying cause says what failed in its message and returns the cause from `source()`, never both, so a report that walks the chain prints each once. The Go package follows Go's own convention instead: its errors include the cause in the message and unwrap to it, so the same failure reads differently in the two languages.

`Options::with_env`, `with_clock` and `with_timer`, and the `Task` type they take, are test hooks for this crate's tests and examples. They are hidden from the docs, unstable and outside the crate's semver guarantees, so they may change or go away in any release.
