//! Writing a feed.

use std::collections::{BTreeMap, HashMap, HashSet};
use std::fmt;
use std::fs::{File, OpenOptions};
use std::hash::{BuildHasher, RandomState};
use std::io::{ErrorKind, Write};
use std::path::Path;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex, Weak};
use std::time::{Duration, Instant};

use chrono::{DateTime, Utc};
use serde::Serialize;

use crate::osc7501::{self, clean};
use crate::rules::*;
use crate::*;

type Getenv = Box<dyn Fn(&str) -> Option<String> + Send + Sync>;
type Now = Box<dyn Fn() -> DateTime<Utc> + Send + Sync>;
type AfterFunc = Box<dyn Fn(Duration, Task) -> Task + Send + Sync>;

/// Work to run once: what [`Options::after_func`] is given and returns.
pub type Task = Box<dyn FnOnce() + Send>;

/// Describes a run.
pub struct Options {
    /// The program as installed, such as "terraform". Required.
    pub app: String,
    pub version: String,
    /// What this run does, for a person.
    pub title: String,
    /// When set, also receives OSC 7501 reports for the root record and the
    /// end. The caller decides when it qualifies: typically standard error
    /// when it is a terminal, `TERM` is not "dumb", and the program is not
    /// printing machine-readable output.
    pub terminal: Option<Box<dyn Write + Send>>,
    /// Replaces `std::env::var`, for tests.
    pub getenv: Getenv,
    /// Replaces `Utc::now`, for tests.
    pub now: Now,
    /// Replaces the timer that writes held reports, for tests: it runs the
    /// task after the duration, on another thread and not before it
    /// returns, and returns a task that stops it.
    pub after_func: AfterFunc,
}

impl Options {
    pub fn new(app: impl Into<String>) -> Self {
        Options {
            app: app.into(),
            version: String::new(),
            title: String::new(),
            terminal: None,
            getenv: Box::new(|k| std::env::var(k).ok()),
            now: Box::new(Utc::now),
            after_func: Box::new(after),
        }
    }
    pub fn version(mut self, v: impl Into<String>) -> Self {
        self.version = v.into();
        self
    }
    pub fn title(mut self, t: impl Into<String>) -> Self {
        self.title = t.into();
        self
    }
    pub fn terminal(mut self, w: impl Write + Send + 'static) -> Self {
        self.terminal = Some(Box::new(w));
        self
    }
}

/// A method's error: input no feed may hold (nothing was written), or a
/// line that had to be shortened or skipped to fit [`MAX_LINE`].
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Error {
    Invalid(String),
    Truncated(TruncatedError),
}

impl fmt::Display for Error {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Error::Invalid(why) => write!(f, "statusfeed: {why}"),
            Error::Truncated(t) => t.fmt(f),
        }
    }
}

impl std::error::Error for Error {}

/// A line did not fit [`MAX_LINE`] once JSON escaping was applied. Unless
/// `skipped`, it was written shorter: a note's detail was cut, or an end's
/// outcome lost the keys in `dropped`, and an `end` that returns it has ended
/// the run. A skipped line was not written; the feed stays open.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TruncatedError {
    pub kind: &'static str,
    pub dropped: Vec<String>,
    pub skipped: bool,
    /// The line was skipped because the file is past [`WRITER_BUDGET`], not
    /// because the line itself is too long.
    pub budget: bool,
    /// The count the run already holds the most of ("records", "links",
    /// "actions" or "notes"), `limit_n` being that most, when the line was
    /// skipped to keep to what a reader keeps.
    pub limit: Option<&'static str>,
    pub limit_n: usize,
}

impl fmt::Display for TruncatedError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        if let Some(limit) = self.limit {
            write!(
                f,
                "statusfeed: a run keeps at most {} {limit}; {} line skipped",
                self.limit_n, self.kind
            )
        } else if self.budget {
            write!(
                f,
                "statusfeed: the feed is past its {WRITER_BUDGET}-byte budget; {} line skipped",
                self.kind
            )
        } else if self.skipped {
            write!(
                f,
                "statusfeed: {} line over {MAX_LINE} bytes; skipped",
                self.kind
            )
        } else if !self.dropped.is_empty() {
            write!(
                f,
                "statusfeed: end line over {MAX_LINE} bytes; dropped outcome keys {}",
                self.dropped.join(", ")
            )
        } else {
            write!(
                f,
                "statusfeed: {} line over {MAX_LINE} bytes; shortened it",
                self.kind
            )
        }
    }
}

/// One run's feed. Its methods take `&self` and are safe to call from
/// several threads. A run with no feed (`STATUS_FEED_DIR` unset, or a write
/// failed) still checks its input and still writes to the terminal.
pub struct Run {
    s: Arc<Shared>,
}

/// What a run and its flush thread share.
struct Shared {
    app: String,
    now: Now,
    after_func: AfterFunc,
    inner: Mutex<Inner>,
}

impl Shared {
    fn lock(&self) -> std::sync::MutexGuard<'_, Inner> {
        self.inner.lock().unwrap_or_else(|p| p.into_inner())
    }
}

struct Inner {
    file: Option<File>,
    id: String,
    term: Option<Box<dyn Write + Send>>,
    ended: bool,
    err: Option<String>,
    /// The file's size; each record's last written report and when; and the
    /// latest report held back by the once-a-second rule.
    written: usize,
    last: HashMap<String, Record>,
    last_at: HashMap<String, DateTime<Utc>>,
    pending: BTreeMap<String, Record>,
    /// The record id of each link key written, the action ids written, and
    /// the notes written, to keep to what a reader keeps.
    links: HashMap<String, String>,
    actions: HashSet<String>,
    notes: usize,
    /// Stops the timer that writes held reports when they are due, so one is
    /// never left waiting on a call that does not come; set while one runs.
    stop_flush: Option<Task>,
}

impl Run {
    /// Begins a run. It opens the run's file when `STATUS_FEED_DIR` names a
    /// directory, and otherwise writes no feed. It fails only for an app name
    /// no run may have.
    pub fn start(o: Options) -> Result<Run, Error> {
        if !osc7501::valid_name(&o.app) {
            return Err(Error::Invalid(format!(
                "app {:?} is outside [A-Za-z0-9_.+-]{{1,32}}",
                o.app
            )));
        }
        let start = (o.now)();
        let mut inner = Inner {
            file: None,
            id: String::new(),
            term: o.terminal,
            ended: false,
            err: None,
            written: 0,
            last: HashMap::new(),
            last_at: HashMap::new(),
            pending: BTreeMap::new(),
            links: HashMap::new(),
            actions: HashSet::new(),
            notes: 0,
            stop_flush: None,
        };
        let dir = (o.getenv)(ENV_DIR).unwrap_or_default();
        if !dir.is_empty() && Path::new(&dir).is_absolute() && Path::new(&dir).is_dir() {
            for _ in 0..3 {
                let id = new_run_id(start, &o.app);
                match create(&Path::new(&dir).join(format!("{id}.jsonl"))) {
                    Ok(f) => {
                        inner.file = Some(f);
                        inner.id = id;
                        break;
                    }
                    Err(e) if e.kind() == ErrorKind::AlreadyExists => continue,
                    Err(e) => {
                        inner.err = Some(e.to_string());
                        break;
                    }
                }
            }
        }
        let run = Run {
            s: Arc::new(Shared {
                app: o.app.clone(),
                now: o.now,
                after_func: o.after_func,
                inner: Mutex::new(inner),
            }),
        };
        let (boot, pidns) = crate::host::host_identity();
        let mut info = RunInfo {
            feed: VERSION.into(),
            run: String::new(),
            app: o.app,
            version: some(clean(&o.version, MAX_VERSION)),
            title: some(clean(&o.title, MAX_TITLE)),
            pid: i64::from(std::process::id()),
            boot: some(boot.clone()),
            pidns: some(pidns.clone()),
            parent: (o.getenv)(ENV_PARENT).filter(|p| valid_run_id(p)),
            origin: BTreeMap::new(),
            t: stamp(start),
        };
        for k in ORIGIN_VARS {
            if let Some(v) = (o.getenv)(k).filter(|v| !v.is_empty()) {
                info.origin.insert(k.to_string(), clean(&v, MAX_ORIGIN));
            }
        }
        let mut inner = run.lock();
        if inner.file.is_some() {
            info.run = inner.id.clone();
            let _ = inner.write("run", &info);
        }
        drop(inner);
        Ok(run)
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, Inner> {
        self.s.lock()
    }

    /// The run id, or `None` when the run writes no feed.
    pub fn id(&self) -> Option<String> {
        let inner = self.lock();
        inner.file.is_some().then(|| inner.id.clone())
    }

    /// Whether the run is writing a feed.
    pub fn enabled(&self) -> bool {
        self.lock().file.is_some()
    }

    /// The last error writing the feed: one that ended it (a failed write),
    /// or a line it shortened or skipped.
    pub fn err(&self) -> Option<String> {
        self.lock().err.clone()
    }

    /// The variable to set on a child process so a host shows its run under
    /// this one: `cmd.env(k, v)`. `None` when the run writes no feed.
    pub fn child_env(&self) -> Option<(&'static str, String)> {
        self.id().map(|id| (ENV_PARENT, id))
    }

    /// Reports a record. It replaces the record with the same id; a `Clear`
    /// removes it and every record beneath it. Text is cleaned to fit. A
    /// report that keeps the record's state and kind is written at most once
    /// a [`PROGRESS_EVERY`]: the latest one waits and goes in with the next
    /// call after that, or before the end line. Past [`WRITER_BUDGET`] only
    /// new records and changes of state or kind are written.
    pub fn status(&self, mut rec: Record) -> Result<(), Error> {
        if rec.state != State::Clear {
            rec.title = rec.title.and_then(|s| some(clean(&s, MAX_TITLE)));
            rec.msg = rec.msg.and_then(|s| some(clean(&s, MAX_MSG)));
            rec.unit = rec.unit.and_then(|s| some(clean(&s, MAX_UNIT)));
        }
        check_record(&rec).map_err(Error::Invalid)?;
        let mut inner = self.lock();
        if inner.ended {
            return Ok(());
        }
        let at = (self.s.now)();
        inner.flush_due(&self.s.app, at);
        if rec.state == State::Clear {
            inner.forget(rec.id.as_deref().unwrap_or(""));
        } else if inner.hold(&rec, at) {
            arm_flush(&self.s, &mut inner, at);
            return Ok(());
        } else if !inner.last.contains_key(rec.id.as_deref().unwrap_or(""))
            && inner.last.len() >= MAX_RECORDS
        {
            return inner.over_count("status", "records", MAX_RECORDS);
        }
        inner.write_status(&self.s.app, rec, at)
    }

    /// Records a place to look, for the record `l.id` or the whole run. Past
    /// [`WRITER_BUDGET`], or past [`MAX_LINKS`] links, it is skipped, with a
    /// `Truncated` error saying so.
    pub fn link(&self, mut l: Link) -> Result<(), Error> {
        l.label = clean(&l.label, MAX_TITLE);
        check_link(&l).map_err(Error::Invalid)?;
        let mut inner = self.lock();
        if inner.ended {
            return Ok(());
        }
        let at = (self.s.now)();
        inner.flush_due(&self.s.app, at);
        let owner = l.id.clone().unwrap_or_default();
        let key = match &l.rel {
            Some(rel) => format!("{owner}\0{rel}"),
            None => format!("{owner}\0\0{}", l.label),
        };
        if !inner.links.contains_key(&key) && inner.links.len() >= MAX_LINKS {
            return inner.over_count("link", "links", MAX_LINKS);
        }
        l.t = stamp(at);
        let res = inner.write("link", &l);
        inner.links.insert(key, owner);
        res
    }

    /// Records what would unblock the record `a.id`. Its command must be one
    /// line the user can run exactly as shown. Past [`MAX_ACTIONS`] action
    /// ids it is skipped, with a `Truncated` error saying so.
    pub fn action(&self, mut a: Action) -> Result<(), Error> {
        a.label = clean(&a.label, MAX_TITLE);
        check_action(&a).map_err(Error::Invalid)?;
        let mut inner = self.lock();
        if inner.ended {
            return Ok(());
        }
        let at = (self.s.now)();
        inner.flush_due(&self.s.app, at);
        let id = a.id.clone().unwrap_or_default();
        if !inner.actions.contains(&id) && inner.actions.len() >= MAX_ACTIONS {
            return inner.over_count("action", "actions", MAX_ACTIONS);
        }
        a.t = stamp(at);
        let res = inner.write("action", &a);
        inner.actions.insert(id);
        res
    }

    /// Records a milestone or a diagnostic. Past [`WRITER_BUDGET`], or past
    /// [`MAX_NOTES`] notes, it is skipped, with a `Truncated` error saying so.
    pub fn note(&self, mut n: Note) -> Result<(), Error> {
        n.msg = clean(&n.msg, MAX_MSG);
        n.detail = n.detail.and_then(|d| some(clean_detail(&d, MAX_DETAIL)));
        n.file = n.file.and_then(|f| some(clean(&f, MAX_FILE)));
        check_note(&n).map_err(Error::Invalid)?;
        let mut inner = self.lock();
        if inner.ended {
            return Ok(());
        }
        let at = (self.s.now)();
        inner.flush_due(&self.s.app, at);
        if inner.notes >= MAX_NOTES {
            return inner.over_count("note", "notes", MAX_NOTES);
        }
        n.t = stamp(at);
        inner.notes += 1;
        inner.write("note", &n)
    }

    /// Writes the run's last line and closes its file, after any report the
    /// throttle held. Call it just before the program exits: `Done` when it
    /// did what it was asked, `Error` when it failed, `Idle` when it was
    /// interrupted, and `Blocked` with a kind when it exits while the work it
    /// started waits on a person (an approval), so a host keeps showing that
    /// record's action until `expires`, never more than [`WAITING_LIMIT`]
    /// after the end. An `Invalid` error means nothing was written and the run
    /// is still open; a `Truncated` one means the run ended with some outcome
    /// keys left out. Later calls do nothing.
    pub fn end(&self, mut e: End) -> Result<(), Error> {
        e.msg = clean(&e.msg, MAX_MSG);
        check_end(&e).map_err(Error::Invalid)?;
        let mut inner = self.lock();
        if inner.ended {
            return Ok(());
        }
        inner.ended = true;
        if let Some(stop) = inner.stop_flush.take() {
            stop();
        }
        let at = (self.s.now)();
        inner.flush_all(&self.s.app, at);
        e.t = stamp(at);
        let res = inner.write("end", &e);
        let mut report = osc7501::Report::new(to_osc(e.state));
        report.kind = e.kind.map(to_osc_kind);
        report.app = self.s.app.clone();
        report.msg = e.msg.clone();
        inner.report(&report);
        inner.file = None;
        res
    }
}

impl Drop for Run {
    /// Stops the flush timer. Held reports go in first, since no later call
    /// or end line will write them.
    fn drop(&mut self) {
        let mut inner = self.lock();
        if inner.ended {
            return;
        }
        let at = (self.s.now)();
        inner.flush_all(&self.s.app, at);
        inner.ended = true;
        if let Some(stop) = inner.stop_flush.take() {
            stop();
        }
    }
}

/// Starts the timer that writes held reports when the earliest is due, if
/// none runs. The timer holds the run only while it writes, never while it
/// waits, so dropping the run is not held up by it.
fn arm_flush(s: &Arc<Shared>, inner: &mut Inner, at: DateTime<Utc>) {
    if inner.stop_flush.is_some() {
        return;
    }
    let Some(due) = inner.next_due(at) else {
        return;
    };
    let weak = Arc::downgrade(s);
    inner.stop_flush = Some((s.after_func)(due, Box::new(move || flush_held(&weak))));
}

/// What the timer runs: writes the held reports that are due, and rearms for
/// any still held, by the run's own clock.
fn flush_held(weak: &Weak<Shared>) {
    let Some(s) = weak.upgrade() else {
        return;
    };
    let mut inner = s.lock();
    inner.stop_flush = None;
    if inner.ended {
        return;
    }
    let now = (s.now)();
    inner.flush_due(&s.app, now);
    arm_flush(&s, &mut inner, now);
}

/// The default timer: a thread that runs `f` after `d` unless stopped first.
fn after(d: Duration, f: Task) -> Task {
    let stopped = Arc::new(AtomicBool::new(false));
    let seen = Arc::clone(&stopped);
    let spawned = std::thread::Builder::new()
        .name("status-feed-flush".into())
        .spawn(move || {
            let deadline = Instant::now() + d;
            while !seen.load(Ordering::Acquire) {
                let left = deadline.saturating_duration_since(Instant::now());
                if left.is_zero() {
                    f();
                    return;
                }
                std::thread::park_timeout(left);
            }
        });
    match spawned {
        Ok(h) => {
            let t = h.thread().clone();
            Box::new(move || {
                stopped.store(true, Ordering::Release);
                t.unpark();
            })
        }
        // A held report then goes in with the next call or the end.
        Err(_) => Box::new(|| {}),
    }
}

impl Inner {
    /// How long until the earliest held report is due, or `None` when none
    /// is held.
    fn next_due(&self, now: DateTime<Utc>) -> Option<Duration> {
        let every = chrono::Duration::from_std(PROGRESS_EVERY).unwrap_or_default();
        self.pending
            .keys()
            .map(|k| {
                self.last_at
                    .get(k)
                    .map_or(chrono::Duration::zero(), |t| *t + every - now)
            })
            .min()
            .map(|d| d.to_std().unwrap_or_default().max(Duration::from_millis(1)))
    }

    /// Appends one line. A failed write ends the feed quietly; a line that had
    /// to be shortened or skipped is recorded and returned. Past the budget
    /// only what a host needs to show the run's state goes in, and the last
    /// MAX_LINE bytes stay free for the end line.
    fn write<T: Serialize + Shorten>(&mut self, kind: &'static str, v: &T) -> Result<(), Error> {
        if self.file.is_none() {
            return Ok(());
        }
        let (line, trunc) = encode(kind, v);
        if let Some(t) = &trunc {
            self.err = Some(t.to_string());
        }
        if let Some(line) = line {
            let over_cap = self.written + line.len() > MAX_FILE_BYTES - MAX_LINE;
            let past_budget = self.written > WRITER_BUDGET && matches!(kind, "note" | "link");
            if kind != "end" && (over_cap || past_budget) {
                let skip = TruncatedError {
                    kind,
                    dropped: Vec::new(),
                    skipped: true,
                    budget: true,
                    limit: None,
                    limit_n: 0,
                };
                self.err = Some(skip.to_string());
                return Err(Error::Truncated(skip));
            }
            self.written += line.len();
            if let Err(e) = self.file.as_mut().map_or(Ok(()), |f| f.write_all(&line)) {
                self.err = Some(e.to_string());
                self.file = None;
            }
        }
        trunc.map_or(Ok(()), |t| Err(Error::Truncated(t)))
    }

    /// Writes `rec` and mirrors the root record to the terminal.
    fn write_status(&mut self, app: &str, mut rec: Record, at: DateTime<Utc>) -> Result<(), Error> {
        rec.t = stamp(at);
        let res = self.write("status", &rec);
        if rec.id.is_none() && rec.state != State::Clear {
            let progress = rec
                .progress
                .or_else(|| rec.done.zip(rec.total).and_then(|(d, t)| percent(d, t)));
            let report = osc7501::Report {
                state: to_osc(rec.state),
                id: String::new(),
                kind: rec.kind.map(to_osc_kind),
                progress: progress.map(|p| p as u8),
                app: app.to_string(),
                title: rec.title.clone().unwrap_or_default(),
                msg: rec.msg.clone().unwrap_or_default(),
            };
            self.report(&report);
        }
        if rec.state != State::Clear {
            let key = rec.id.clone().unwrap_or_default();
            self.pending.remove(&key);
            self.last_at.insert(key.clone(), at);
            self.last.insert(key, rec);
        }
        res
    }

    /// Whether `rec` waits instead of being written now. A report that keeps
    /// its record's state and kind goes in at most once a PROGRESS_EVERY, the
    /// latest one held until then; past WRITER_BUDGET it is dropped. A new
    /// record or a change of state or kind is written at once.
    fn hold(&mut self, rec: &Record, at: DateTime<Utc>) -> bool {
        let key = rec.id.clone().unwrap_or_default();
        let Some(prev) = self.last.get(&key) else {
            return false;
        };
        if prev.state != rec.state || prev.kind != rec.kind {
            return false;
        }
        if self.written > WRITER_BUDGET {
            self.pending.remove(&key);
            return true;
        }
        let since = self
            .last_at
            .get(&key)
            .map_or(chrono::Duration::MAX, |t| at.signed_duration_since(*t));
        if since < chrono::Duration::from_std(PROGRESS_EVERY).unwrap_or_default() {
            self.pending.insert(key, rec.clone());
            return true;
        }
        false
    }

    /// Writes held reports whose wait is over.
    fn flush_due(&mut self, app: &str, at: DateTime<Utc>) {
        let every = chrono::Duration::from_std(PROGRESS_EVERY).unwrap_or_default();
        let due: Vec<String> = self
            .pending
            .keys()
            .filter(|k| {
                self.last_at
                    .get(*k)
                    .is_none_or(|t| at.signed_duration_since(*t) >= every)
            })
            .cloned()
            .collect();
        for k in due {
            if let Some(rec) = self.pending.remove(&k) {
                let _ = self.write_status(app, rec, at);
            }
        }
    }

    /// Writes every held report, before the end line.
    fn flush_all(&mut self, app: &str, at: DateTime<Utc>) {
        for (_, rec) in std::mem::take(&mut self.pending) {
            let _ = self.write_status(app, rec, at);
        }
    }

    /// Drops what the throttle and the counts remember of `id` and everything
    /// beneath it, as a clear removes them for a reader.
    fn forget(&mut self, id: &str) {
        let under = |k: &String| {
            id.is_empty() || k == id || k.strip_prefix(id).is_some_and(|rest| rest.starts_with('/'))
        };
        self.last.retain(|k, _| !under(k));
        self.last_at.retain(|k, _| !under(k));
        self.pending.retain(|k, _| !under(k));
        self.links.retain(|_, owner| !under(owner));
        self.actions.retain(|k| !under(k));
    }

    /// Records and returns a skip for a line past what a reader keeps:
    /// MAX_RECORDS records at once, MAX_LINKS links, MAX_ACTIONS actions,
    /// MAX_NOTES notes.
    fn over_count(
        &mut self,
        kind: &'static str,
        limit: &'static str,
        n: usize,
    ) -> Result<(), Error> {
        let skip = TruncatedError {
            kind,
            dropped: Vec::new(),
            skipped: true,
            budget: false,
            limit: Some(limit),
            limit_n: n,
        };
        self.err = Some(skip.to_string());
        Err(Error::Truncated(skip))
    }

    fn report(&mut self, r: &osc7501::Report) {
        if let (Some(term), Ok(seq)) = (self.term.as_mut(), osc7501::encode(r)) {
            let _ = term.write_all(seq.as_bytes());
            let _ = term.flush();
        }
    }
}

/// Lines that can be shortened to fit: a note's detail, an end's outcome.
trait Shorten: Clone {
    /// A shorter copy and what was cut, or `None` when nothing can go.
    fn shorten(&self) -> Option<(Self, Option<String>)> {
        None
    }
}

impl Shorten for RunInfo {}
impl Shorten for Record {}
impl Shorten for Link {}
impl Shorten for Action {}

impl Shorten for Note {
    fn shorten(&self) -> Option<(Self, Option<String>)> {
        let detail = self.detail.as_ref()?;
        let mut n = self.clone();
        n.detail = some(osc7501::cut(detail, detail.len() / 2));
        Some((n, None))
    }
}

impl Shorten for End {
    fn shorten(&self) -> Option<(Self, Option<String>)> {
        let last = self.outcome.keys().next_back()?.clone();
        let mut e = self.clone();
        e.outcome.remove(&last);
        Some((e, Some(last)))
    }
}

/// Renders `v` as one line with its type first. When escaping pushes it past
/// MAX_LINE it shortens what it can and says so beside the line it returns;
/// a line it cannot shorten comes back `None`.
fn encode<T: Serialize + Shorten>(
    kind: &'static str,
    v: &T,
) -> (Option<Vec<u8>>, Option<TruncatedError>) {
    let mut cur = v.clone();
    let mut dropped = Vec::new();
    let mut shortened = false;
    loop {
        let Ok(line) = line(kind, &cur) else {
            return (
                None,
                Some(TruncatedError {
                    kind,
                    dropped: Vec::new(),
                    skipped: true,
                    budget: false,
                    limit: None,
                    limit_n: 0,
                }),
            );
        };
        if line.len() <= MAX_LINE {
            let trunc = (shortened || !dropped.is_empty()).then(|| TruncatedError {
                kind,
                dropped: dropped.clone(),
                skipped: false,
                budget: false,
                limit: None,
                limit_n: 0,
            });
            return (Some(line), trunc);
        }
        match cur.shorten() {
            Some((next, key)) => {
                if let Some(k) = key {
                    dropped.insert(0, k);
                }
                shortened = true;
                cur = next;
            }
            None => {
                return (
                    None,
                    Some(TruncatedError {
                        kind,
                        dropped: Vec::new(),
                        skipped: true,
                        budget: false,
                        limit: None,
                        limit_n: 0,
                    }),
                )
            }
        }
    }
}

fn line<T: Serialize>(kind: &str, v: &T) -> serde_json::Result<Vec<u8>> {
    let body = serde_json::to_vec(v)?;
    let mut out = Vec::with_capacity(body.len() + kind.len() + 12);
    out.extend_from_slice(b"{\"type\":\"");
    out.extend_from_slice(kind.as_bytes());
    out.push(b'"');
    if body.len() > 2 {
        out.push(b',');
    }
    out.extend_from_slice(&body[1..]);
    out.push(b'\n');
    Ok(out)
}

fn create(path: &Path) -> std::io::Result<File> {
    let mut o = OpenOptions::new();
    o.write(true).append(true).create_new(true);
    #[cfg(unix)]
    std::os::unix::fs::OpenOptionsExt::mode(&mut o, 0o600);
    o.open(path)
}

fn some(s: String) -> Option<String> {
    (!s.is_empty()).then_some(s)
}

fn to_osc_kind(k: Kind) -> osc7501::Kind {
    match k {
        Kind::Permission => osc7501::Kind::Permission,
        Kind::Question => osc7501::Kind::Question,
        Kind::Auth => osc7501::Kind::Auth,
    }
}

fn to_osc(s: State) -> osc7501::State {
    match s {
        State::Idle => osc7501::State::Idle,
        State::Working => osc7501::State::Working,
        State::Blocked => osc7501::State::Blocked,
        State::Done => osc7501::State::Done,
        State::Error => osc7501::State::Error,
        State::Clear => osc7501::State::Clear,
    }
}

pub(crate) fn stamp(t: DateTime<Utc>) -> String {
    t.format("%Y-%m-%dT%H:%M:%S%.3fZ").to_string()
}

fn new_run_id(t: DateTime<Utc>, app: &str) -> String {
    run_id_for(t, app, std::process::id())
}

/// `<time>-<app>-<pid>-<random>`, the app cut so the id keeps to the 64
/// characters a run id may have whatever the pid's length.
fn run_id_for(t: DateTime<Utc>, app: &str, pid: u32) -> String {
    let random = RandomState::new().hash_one((t.timestamp_nanos_opt(), pid)) & 0xff_ffff;
    let head = format!("{}-", t.format("%Y%m%dT%H%M%SZ"));
    let rest = format!("-{pid}-{random:06x}");
    let mut safe = app.replace('+', "_");
    let room = 64usize.saturating_sub(head.len() + rest.len()).max(1);
    safe.truncate(room);
    format!("{head}{safe}{rest}")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_default_timer_runs_once_unless_stopped() {
        let (tx, rx) = std::sync::mpsc::channel();
        let _stop = after(
            Duration::from_millis(10),
            Box::new(move || tx.send(()).unwrap()),
        );
        rx.recv_timeout(Duration::from_secs(2))
            .expect("the task ran");
        let (tx, rx) = std::sync::mpsc::channel::<()>();
        let stop = after(
            Duration::from_secs(60),
            Box::new(move || tx.send(()).unwrap()),
        );
        stop();
        // A stopped timer drops its task unrun, which closes the channel.
        assert_eq!(
            rx.recv_timeout(Duration::from_secs(2)),
            Err(std::sync::mpsc::RecvTimeoutError::Disconnected)
        );
    }

    #[test]
    fn run_ids_fit_with_a_long_app_and_pid() {
        let id = run_id_for(Utc::now(), &"a".repeat(32), u32::MAX);
        assert!(
            id.len() <= 64 && valid_run_id(&id),
            "{id} ({} bytes)",
            id.len()
        );
    }
}
