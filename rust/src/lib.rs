//! Status feeds: one JSON-lines file per run of a command-line program, in a
//! directory its host names with `STATUS_FEED_DIR`, carrying OSC 7501 records
//! plus links, actions, notes and the run's end. `SPEC.md` at the root of
//! this repository is the format; this crate writes and reads it, and the Go
//! package beside it does the same.
//!
//! A writer:
//!
//! ```no_run
//! use status_feed::{End, Options, Record, Run, State};
//!
//! let run = Run::start(Options::new("shipit")).unwrap();
//! run.status(Record::new(State::Working).msg("Releasing api")).ok();
//! run.end(End::new(0, State::Done, "api serves 2.4.1")).ok();
//! ```
//!
//! A host reads each file with [`read_file`] and decides liveness with
//! [`Feed::condition`] for [`Here::this_host`].
//!
//! An error with an underlying cause says what failed in its message and
//! returns the cause from `source()`, never both, so a report that walks the
//! chain prints each once: [`Error::Io`] and [`ReadError::Io`] do this.
//!
//! `Options::with_env`, `with_clock` and `with_timer`, and the `Task` type,
//! are test hooks hidden from these docs: they are unstable, outside the
//! crate's semver guarantees, and may change or go away in any release.

use std::collections::BTreeMap;

use serde::Serialize;
use serde_json::Value;

mod alive;
mod host;
mod open;
pub mod osc7501;
mod reader;
mod rules;
mod writer;

pub use alive::alive;
pub use host::Here;
pub use reader::{read, read_file, Condition, Feed, Problem, ReadError};
pub use rules::{Invalid, Rule};
pub use writer::{Cause, Countable, Error, LineKind, Options, Run, Task, TruncatedError};

/// The feed format version this crate writes and reads.
pub const VERSION: &str = "1.0";
/// The variable a host sets to the directory feeds go in.
pub const ENV_DIR: &str = "STATUS_FEED_DIR";
/// The variable a run sets for its children to the run's id.
pub const ENV_PARENT: &str = "STATUS_FEED_PARENT";

/// Limits from SPEC.md, in bytes unless named otherwise.
pub const MAX_LINE: usize = 8192;
pub const MAX_TITLE: usize = osc7501::MAX_TITLE;
pub const MAX_MSG: usize = osc7501::MAX_MSG;
pub const MAX_DETAIL: usize = 4096;
pub const MAX_COMMAND: usize = 2048;
pub const MAX_URL: usize = 2048;
pub const MAX_FILE: usize = 1024;
pub const MAX_UNIT: usize = 32;
pub const MAX_VERSION: usize = 64;
pub const MAX_ORIGIN: usize = 256;
/// Most keys in an end's outcome.
pub const MAX_OUTCOME: usize = 32;
/// Longest string value in an end's outcome.
pub const MAX_SCALAR: usize = 256;
/// Longest `boot` or `pidns` fingerprint.
pub const MAX_IDENTITY: usize = 64;

/// What the reader keeps of one file, so a feed that grows without end cannot
/// exhaust a host's memory. Past any of them it stops reading or keeping more
/// and marks the feed truncated.
pub const MAX_FILE_BYTES: usize = 16 << 20;
pub const MAX_RECORDS: usize = 256;
pub const MAX_LINKS: usize = 256;
pub const MAX_ACTIONS: usize = 256;
pub const MAX_NOTES: usize = 1024;
pub const MAX_IGNORED: usize = 1024;

/// Past this many bytes a writer writes only new records, changes of state
/// or kind, actions and the end, keeping the last [`MAX_LINE`] bytes for the
/// end line.
pub const WRITER_BUDGET: usize = MAX_FILE_BYTES - (1 << 20);
/// A report that keeps its record's state and kind is written at most this
/// often; the latest one waits.
pub const PROGRESS_EVERY: std::time::Duration = std::time::Duration::from_secs(1);
/// How long after a blocked end a reader keeps its wait live at most, and how
/// long after its last line an unverifiable run stays unknown.
pub const WAITING_LIMIT: std::time::Duration = std::time::Duration::from_secs(24 * 60 * 60);

/// The environment variables a run line records under `origin`, so a host
/// can tie a run to an agent's session or tool call.
pub const ORIGIN_VARS: [&str; 4] = [
    "TRACEPARENT",
    "CLAUDE_CODE_SESSION_ID",
    "CODEX_THREAD_ID",
    "CODEX_TOOL_CALL_ID",
];

/// A record's or a run's state, as OSC 7501 defines it.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum State {
    Idle,
    Working,
    Blocked,
    Done,
    Error,
    /// Not a state a record holds: it removes the record and every record
    /// beneath it.
    Clear,
}

impl State {
    pub fn as_str(self) -> &'static str {
        match self {
            State::Idle => "idle",
            State::Working => "working",
            State::Blocked => "blocked",
            State::Done => "done",
            State::Error => "error",
            State::Clear => "clear",
        }
    }

    pub(crate) fn parse(s: &str) -> Option<State> {
        Some(match s {
            "idle" => State::Idle,
            "working" => State::Working,
            "blocked" => State::Blocked,
            "done" => State::Done,
            "error" => State::Error,
            "clear" => State::Clear,
            _ => return None,
        })
    }
}

/// What a blocked record waits on.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Kind {
    Permission,
    Question,
    Auth,
}

impl Kind {
    pub(crate) fn parse(s: &str) -> Option<Kind> {
        Some(match s {
            "permission" => Kind::Permission,
            "question" => Kind::Question,
            "auth" => Kind::Auth,
            _ => return None,
        })
    }
}

/// A note's severity.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Level {
    Info,
    Warn,
    Error,
}

impl Level {
    pub(crate) fn parse(s: &str) -> Option<Level> {
        Some(match s {
            "info" => Level::Info,
            "warn" => Level::Warn,
            "error" => Level::Error,
            _ => return None,
        })
    }
}

/// A feed's first line.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct RunInfo {
    pub feed: String,
    pub run: String,
    pub app: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub version: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub title: Option<String>,
    pub pid: i64,
    /// A fingerprint of the writer's boot session: with `pidns`, where `pid`
    /// means something. A host whose own differ cannot check the pid.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub boot: Option<String>,
    /// On Linux, a fingerprint of the writer's pid namespace.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub pidns: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub parent: Option<String>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub origin: BTreeMap<String, String>,
    pub t: String,
}

/// One OSC 7501 record. An id of `None` is the root record.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct Record {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub id: Option<String>,
    pub state: State,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub kind: Option<Kind>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub progress: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub done: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub total: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub unit: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub title: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub msg: Option<String>,
    /// When it was written; set by the writer.
    pub t: String,
}

impl Record {
    /// A root record in `state`; the builder methods fill in the rest.
    pub fn new(state: State) -> Self {
        Record {
            id: None,
            state,
            kind: None,
            progress: None,
            done: None,
            total: None,
            unit: None,
            title: None,
            msg: None,
            t: String::new(),
        }
    }
    pub fn id(mut self, id: impl Into<String>) -> Self {
        self.id = Some(id.into());
        self
    }
    pub fn kind(mut self, kind: Kind) -> Self {
        self.kind = Some(kind);
        self
    }
    pub fn progress(mut self, percent: i64) -> Self {
        self.progress = Some(percent);
        self
    }
    /// `done` of `total`, counting `unit`.
    pub fn count(mut self, done: i64, total: i64, unit: impl Into<String>) -> Self {
        self.done = Some(done);
        self.total = Some(total);
        let unit = unit.into();
        self.unit = (!unit.is_empty()).then_some(unit);
        self
    }
    pub fn title(mut self, title: impl Into<String>) -> Self {
        self.title = Some(title.into());
        self
    }
    pub fn msg(mut self, msg: impl Into<String>) -> Self {
        self.msg = Some(msg.into());
        self
    }
}

/// A place to look, for a record or (id `None`) the run.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct Link {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub rel: Option<String>,
    pub label: String,
    pub url: String,
    pub t: String,
}

impl Link {
    pub fn new(label: impl Into<String>, url: impl Into<String>) -> Self {
        Link {
            id: None,
            rel: None,
            label: label.into(),
            url: url.into(),
            t: String::new(),
        }
    }
    pub fn id(mut self, id: impl Into<String>) -> Self {
        self.id = Some(id.into());
        self
    }
    pub fn rel(mut self, rel: impl Into<String>) -> Self {
        self.rel = Some(rel.into());
        self
    }
}

/// What would unblock a blocked record. Hosts show it; they never run it on
/// their own.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct Action {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub id: Option<String>,
    pub label: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub command: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub url: Option<String>,
    pub t: String,
}

impl Action {
    /// An action running `command`, a line the user may run exactly as shown.
    pub fn command(label: impl Into<String>, command: impl Into<String>) -> Self {
        Action {
            id: None,
            label: label.into(),
            command: Some(command.into()),
            url: None,
            t: String::new(),
        }
    }
    /// An action opening `url`.
    pub fn url(label: impl Into<String>, url: impl Into<String>) -> Self {
        Action {
            id: None,
            label: label.into(),
            command: None,
            url: Some(url.into()),
            t: String::new(),
        }
    }
    pub fn id(mut self, id: impl Into<String>) -> Self {
        self.id = Some(id.into());
        self
    }
}

/// A milestone or a diagnostic.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct Note {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub id: Option<String>,
    pub level: Level,
    pub msg: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub detail: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub file: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub line: Option<i64>,
    pub t: String,
}

impl Note {
    pub fn new(level: Level, msg: impl Into<String>) -> Self {
        Note {
            id: None,
            level,
            msg: msg.into(),
            detail: None,
            file: None,
            line: None,
            t: String::new(),
        }
    }
    pub fn id(mut self, id: impl Into<String>) -> Self {
        self.id = Some(id.into());
        self
    }
    pub fn detail(mut self, detail: impl Into<String>) -> Self {
        self.detail = Some(detail.into());
        self
    }
    /// The file and line it refers to; a line of 0 leaves the line out.
    pub fn at(mut self, file: impl Into<String>, line: i64) -> Self {
        self.file = Some(file.into());
        self.line = (line > 0).then_some(line);
        self
    }
}

/// A run's last line. Outcome values are strings, finite numbers or booleans.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct End {
    pub exit: i64,
    pub state: State,
    /// With `State::Blocked` only: what the work the program left running
    /// waits on.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub kind: Option<Kind>,
    /// With `State::Blocked` only: an RFC 3339 time after which a host stops
    /// showing the wait as live. A reader never keeps it past
    /// [`WAITING_LIMIT`] after the end.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub expires: Option<String>,
    pub msg: String,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub outcome: BTreeMap<String, Value>,
    pub t: String,
}

impl End {
    /// `state` is `Done` when the run did what it was asked, `Error` when it
    /// failed, `Idle` when it was interrupted, and `Blocked` (with
    /// [`End::kind`]) when it exits while the work it started waits on a
    /// person, so a host keeps showing that record's action.
    pub fn new(exit: i64, state: State, msg: impl Into<String>) -> Self {
        End {
            exit,
            state,
            kind: None,
            expires: None,
            msg: msg.into(),
            outcome: BTreeMap::new(),
            t: String::new(),
        }
    }
    pub fn outcome(mut self, key: impl Into<String>, value: impl Into<Value>) -> Self {
        self.outcome.insert(key.into(), value.into());
        self
    }
    /// What a blocked end waits on.
    pub fn kind(mut self, kind: Kind) -> Self {
        self.kind = Some(kind);
        self
    }
    /// When a blocked end's wait stops being shown as live.
    pub fn expires(mut self, at: chrono::DateTime<chrono::Utc>) -> Self {
        self.expires = Some(writer::stamp(at));
        self
    }
}

/// `done` out of `total` as a whole percentage, or `None` when `total` is not
/// positive.
pub fn percent(done: i64, total: i64) -> Option<i64> {
    // In i128, done * 100 cannot overflow for any i64 done.
    (total > 0).then(|| (i128::from(done) * 100 / i128::from(total)).clamp(0, 100) as i64)
}
