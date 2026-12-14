//! Reading a feed: SPEC.md's "Reading a feed" rules.

use std::cell::RefCell;
use std::collections::{BTreeMap, HashMap};
use std::fmt;
use std::io::{self, BufRead, BufReader, Read};
use std::path::Path;

use chrono::{DateTime, FixedOffset, Utc};
use serde::de::{self, DeserializeSeed, Deserializer, MapAccess, SeqAccess, Visitor};
use serde::Serialize;
use serde_json::{Map, Value};

use crate::open::{open_no_follow, OpenError};
use crate::rules::*;
use crate::*;

/// A line a reader ignored because it broke a rule. The reason is this
/// crate's wording, not part of the format.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Problem {
    pub line: usize,
    pub reason: String,
}

/// The state a reader derives from a feed's lines.
#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct Feed {
    pub run: RunInfo,
    /// Sorted by id, the root record first.
    pub records: Vec<Record>,
    pub links: Vec<Link>,
    /// The latest action per record.
    pub actions: Vec<Action>,
    pub notes: Vec<Note>,
    pub end: Option<End>,
    pub ignored: Vec<Problem>,
    /// The last line had no line feed yet and was left unread, as a writer
    /// may still be writing it.
    pub partial: bool,
    /// The reader stopped short of the file: it passed [`MAX_FILE_BYTES`], or
    /// held as many records, links, actions, notes or ignored lines as it
    /// keeps.
    pub truncated: bool,
    /// The latest `t` among the lines read.
    #[serde(skip)]
    last: Option<DateTime<FixedOffset>>,
}

/// Why a feed could not be read.
#[non_exhaustive]
#[derive(Debug)]
pub enum ReadError {
    /// The file is not a feed a host reads: its first line is not a valid run
    /// line of a known major version, or its run id is not its file name.
    NotFeed(String),
    /// A path SPEC.md has hosts ignore: a symbolic link, something other than
    /// a regular file, or (on Unix-like systems) another user's file.
    Refused(&'static str),
    Io(io::Error),
}

impl fmt::Display for ReadError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            ReadError::NotFeed(why) => write!(f, "statusfeed: not a status feed: {why}"),
            ReadError::Refused(why) => write!(f, "statusfeed: refused to open: {why}"),
            // The I/O error is the source, so a report that walks the
            // chain does not print it twice.
            ReadError::Io(_) => f.write_str("statusfeed: reading the feed failed"),
        }
    }
}

impl std::error::Error for ReadError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            ReadError::Io(e) => Some(e),
            _ => None,
        }
    }
}

/// Whether a run ended, is running, stopped without a report, or cannot be
/// checked here.
#[non_exhaustive]
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Condition {
    Ended,
    Running,
    Lost,
    /// No end written, and its pid means another process here: it was
    /// written in another boot session or pid namespace (a container, a VM,
    /// WSL). A host shows it as running, marked unverified, until
    /// [`WAITING_LIMIT`] after its last line, when it reads as lost.
    Unknown,
}

/// How far ahead of the reader's clock a writer's clock may run before its
/// times are not trusted.
const FUTURE_SLACK: chrono::Duration = chrono::Duration::hours(1);

fn waiting_limit() -> chrono::Duration {
    chrono::Duration::from_std(WAITING_LIMIT).unwrap_or(chrono::Duration::MAX)
}

impl Feed {
    /// How the run stands for `here`, usually [`Here::this_host`] at
    /// `Utc::now()`. A run written in this boot session and pid namespace is
    /// `Running` while `here.alive` finds its process, which checks the start
    /// time so a reused pid does not count. One written elsewhere is
    /// `Unknown` rather than checked against the wrong process, and `Lost`
    /// once [`WAITING_LIMIT`] has passed since its last kept line, or at once
    /// when that line is dated more than an hour ahead of `here.now` (the current time when unset).
    pub fn condition(&self, here: &Here) -> Condition {
        let now = here.time();
        if self.end.is_some() {
            return Condition::Ended;
        }
        if !here.same_host(&self.run) {
            // A last line dated well ahead of now cannot be trusted to bound
            // the run, so it cannot keep the run unknown either.
            return match self.last {
                Some(last)
                    if last <= now + FUTURE_SLACK
                        && now.signed_duration_since(last) <= waiting_limit() =>
                {
                    Condition::Unknown
                }
                _ => Condition::Lost,
            };
        }
        let Ok(since) = DateTime::parse_from_rfc3339(&self.run.t) else {
            return Condition::Lost;
        };
        // A run line dated well ahead of now would let any older process
        // with its pid pass the start-time check, so it cannot be running.
        if since > now + FUTURE_SLACK {
            return Condition::Lost;
        }
        let alive = here.alive.unwrap_or(&crate::alive);
        if alive(self.run.pid, since) {
            Condition::Running
        } else {
            Condition::Lost
        }
    }

    /// Whether the run ended blocked and its wait is still live at
    /// `here.now`: the program exited while the work it ran waits on a
    /// person. It lasts until the end's `expires`, and never past
    /// [`WAITING_LIMIT`] after the end. An end dated more than an hour ahead
    /// of `here.now` keeps no wait live.
    pub fn waiting(&self, here: &Here) -> bool {
        let now = here.time();
        let Some(end) = self.end.as_ref().filter(|e| e.state == State::Blocked) else {
            return false;
        };
        let Ok(ended) = DateTime::parse_from_rfc3339(&end.t) else {
            return false;
        };
        // An end dated well ahead of now cannot bound the wait, so it does
        // not keep one live.
        if ended > now + FUTURE_SLACK {
            return false;
        }
        let mut until = ended.with_timezone(&Utc) + waiting_limit();
        if let Some(e) = end
            .expires
            .as_deref()
            .and_then(|x| DateTime::parse_from_rfc3339(x).ok())
        {
            until = until.min(e.with_timezone(&Utc));
        }
        now < until
    }

    /// The records a host shows as current: all of them while the run is
    /// running or unknown; once it ended or was lost, only done and error
    /// records, as a terminal drops working and blocked records when a
    /// program exits, plus blocked records while a blocked end is waiting.
    pub fn live(&self, c: Condition, here: &Here) -> Vec<&Record> {
        if matches!(c, Condition::Running | Condition::Unknown) {
            return self.records.iter().collect();
        }
        let waiting = self.waiting(here);
        self.records
            .iter()
            .filter(|r| {
                matches!(r.state, State::Done | State::Error)
                    || (r.state == State::Blocked && waiting)
            })
            .collect()
    }

    /// The actions a host shows: those whose record is blocked, while the run
    /// is running or unknown, or while a blocked end is waiting.
    pub fn live_actions(&self, c: Condition, here: &Here) -> Vec<&Action> {
        if !matches!(c, Condition::Running | Condition::Unknown) && !self.waiting(here) {
            return Vec::new();
        }
        let blocked: Vec<Option<&str>> = self
            .records
            .iter()
            .filter(|r| r.state == State::Blocked)
            .map(|r| r.id.as_deref())
            .collect();
        self.actions
            .iter()
            .filter(|a| blocked.contains(&a.id.as_deref()))
            .collect()
    }
}

/// Reads the feed at `path`: a regular file, opened without following a
/// symbolic link, whose run id is its name without ".jsonl".
pub fn read_file(path: impl AsRef<Path>) -> Result<Feed, ReadError> {
    let path = path.as_ref();
    let file = open_no_follow(path).map_err(|e| match e {
        OpenError::Refused(why) => ReadError::Refused(why),
        OpenError::Io(e) => ReadError::Io(e),
    })?;
    let feed = read(file)?;
    let name = path
        .file_name()
        .and_then(|n| n.to_str())
        .and_then(|n| n.strip_suffix(".jsonl"))
        .unwrap_or("");
    if feed.run.run != name {
        return Err(ReadError::NotFeed(format!(
            "run {:?} does not match the file name",
            feed.run.run
        )));
    }
    Ok(feed)
}

/// Derives a feed's state from its lines. Every line after the first that
/// breaks a rule is listed in `ignored`; a bad first line is a
/// [`ReadError::NotFeed`]. No line is held past [`MAX_LINE`] bytes, no more
/// than [`MAX_FILE_BYTES`] of the input is read, and what is kept is bounded
/// as `truncated` says.
pub fn read(r: impl Read) -> Result<Feed, ReadError> {
    let mut br = BufReader::with_capacity(MAX_LINE, r.take(MAX_FILE_BYTES as u64 + 1));
    let mut state = State_::default();
    let mut n = 0usize;
    let mut partial;
    let mut line = Vec::with_capacity(256);
    loop {
        line.clear();
        let (complete, over) = read_line(&mut br, &mut line).map_err(ReadError::Io)?;
        if !complete {
            partial = !line.is_empty() || over;
            break;
        }
        n += 1;
        let reason = if over {
            Some(format!("over {MAX_LINE} bytes"))
        } else {
            state.apply(n, &line).err()
        };
        if let Some(reason) = reason {
            if n == 1 {
                return Err(ReadError::NotFeed(format!("line 1: {reason}")));
            }
            if state.ignored.len() == MAX_IGNORED {
                state.truncated = true;
            } else {
                state.ignored.push(Problem { line: n, reason });
            }
        }
    }
    if br.get_ref().limit() == 0 {
        state.truncated = true;
        partial = false;
    }
    let Some(run) = state.run else {
        return Err(ReadError::NotFeed("no complete line".into()));
    };
    let mut records: Vec<Record> = state.records.into_values().collect();
    records.sort_by(|a, b| {
        a.id.as_deref()
            .unwrap_or("")
            .cmp(b.id.as_deref().unwrap_or(""))
    });
    Ok(Feed {
        run,
        records,
        links: state.links,
        actions: state.actions,
        notes: state.notes,
        end: state.end,
        ignored: state.ignored,
        partial,
        truncated: state.truncated,
        last: state.last,
    })
}

/// Reads one line into `out`, keeping at most MAX_LINE bytes of it. Returns
/// whether the line ended with a line feed, and whether it was over the
/// limit (then `out` is left empty).
fn read_line(br: &mut impl BufRead, out: &mut Vec<u8>) -> io::Result<(bool, bool)> {
    let mut over = false;
    loop {
        let buf = br.fill_buf()?;
        if buf.is_empty() {
            return Ok((false, over));
        }
        let (take, done) = match buf.iter().position(|&b| b == b'\n') {
            Some(i) => (i + 1, true),
            None => (buf.len(), false),
        };
        if !over && out.len() + take <= MAX_LINE {
            out.extend_from_slice(&buf[..take]);
        } else {
            over = true;
            out.clear();
        }
        br.consume(take);
        if done {
            return Ok((true, over));
        }
    }
}

#[derive(Default)]
struct State_ {
    run: Option<RunInfo>,
    records: HashMap<String, Record>,
    links: Vec<Link>,
    actions: Vec<Action>,
    notes: Vec<Note>,
    end: Option<End>,
    ignored: Vec<Problem>,
    truncated: bool,
    last: Option<DateTime<FixedOffset>>,
}

impl State_ {
    /// Folds one line into the feed, or says why it was ignored. Only a line
    /// the reader kept says the run was alive then, so only its time counts
    /// toward the last line's.
    fn apply(&mut self, n: usize, line: &[u8]) -> Result<(), String> {
        let at = self.apply_line(n, line)?;
        if self.last.is_none_or(|l| at > l) {
            self.last = Some(at);
        }
        Ok(())
    }

    fn apply_line(&mut self, n: usize, line: &[u8]) -> Result<DateTime<FixedOffset>, String> {
        let m = parse_object(line)?;
        let (Some(kind), Some(t)) = (get_str(&m, "type")?, get_str(&m, "t")?) else {
            return Err("no type or no t".into());
        };
        let Ok(at) = DateTime::parse_from_rfc3339(&t) else {
            return Err(format!("t {t:?} is not an RFC 3339 time"));
        };
        if n == 1 {
            if kind != "run" {
                return Err("the first line is not a run line".into());
            }
            let run = RunInfo {
                feed: get_str(&m, "feed")?.unwrap_or_default(),
                run: get_str(&m, "run")?.unwrap_or_default(),
                app: get_str(&m, "app")?.unwrap_or_default(),
                version: get_str(&m, "version")?,
                title: get_str(&m, "title")?,
                pid: get_int(&m, "pid")?.unwrap_or(0),
                boot: get_str(&m, "boot")?,
                pidns: get_str(&m, "pidns")?,
                parent: get_str(&m, "parent")?,
                origin: get_str_map(&m, "origin")?,
                t,
            };
            check_run(&run).map_err(|e| e.to_string())?;
            self.run = Some(run);
            return Ok(at);
        }
        if kind == "run" {
            return Err("a feed has one run line".into());
        }
        if self.end.is_some() {
            return Err("a line after the end".into());
        }
        match kind.as_str() {
            "status" => {
                let state = get_str(&m, "state")?.unwrap_or_default();
                let state =
                    State::parse(&state).ok_or_else(|| format!("unknown state {state:?}"))?;
                let kind = match get_str(&m, "kind")? {
                    Some(k) => Some(Kind::parse(&k).ok_or_else(|| format!("unknown kind {k:?}"))?),
                    None => None,
                };
                let r = Record {
                    id: get_str(&m, "id")?,
                    state,
                    kind,
                    progress: get_int(&m, "progress")?,
                    done: get_int(&m, "done")?,
                    total: get_int(&m, "total")?,
                    unit: get_str(&m, "unit")?,
                    title: get_str(&m, "title")?,
                    msg: get_str(&m, "msg")?,
                    t,
                };
                check_record(&r).map_err(|e| e.to_string())?;
                let key = r.id.clone().unwrap_or_default();
                if r.state == State::Clear {
                    self.clear(&key);
                } else if !self.records.contains_key(&key) && self.records.len() == MAX_RECORDS {
                    self.truncated = true;
                } else {
                    self.records.insert(key, r);
                }
            }
            "link" => {
                let l = Link {
                    id: get_str(&m, "id")?,
                    rel: get_str(&m, "rel")?,
                    label: get_str(&m, "label")?.unwrap_or_default(),
                    url: get_str(&m, "url")?.unwrap_or_default(),
                    t,
                };
                check_link(&l).map_err(|e| e.to_string())?;
                let same = |old: &Link| {
                    old.id == l.id
                        && if l.rel.is_some() {
                            old.rel == l.rel
                        } else {
                            old.rel.is_none() && old.label == l.label
                        }
                };
                match self.links.iter().position(same) {
                    Some(i) => self.links[i] = l,
                    None if self.links.len() == MAX_LINKS => self.truncated = true,
                    None => self.links.push(l),
                }
            }
            "action" => {
                let a = Action {
                    id: get_str(&m, "id")?,
                    label: get_str(&m, "label")?.unwrap_or_default(),
                    command: get_str(&m, "command")?,
                    url: get_str(&m, "url")?,
                    t,
                };
                check_action(&a).map_err(|e| e.to_string())?;
                match self.actions.iter().position(|old| old.id == a.id) {
                    Some(i) => self.actions[i] = a,
                    None if self.actions.len() == MAX_ACTIONS => self.truncated = true,
                    None => self.actions.push(a),
                }
            }
            "note" => {
                let level = get_str(&m, "level")?.unwrap_or_default();
                let level =
                    Level::parse(&level).ok_or_else(|| format!("unknown level {level:?}"))?;
                let nt = Note {
                    id: get_str(&m, "id")?,
                    level,
                    msg: get_str(&m, "msg")?.unwrap_or_default(),
                    detail: get_str(&m, "detail")?,
                    file: get_str(&m, "file")?,
                    line: get_int(&m, "line")?,
                    t,
                };
                check_note(&nt).map_err(|e| e.to_string())?;
                if self.notes.len() == MAX_NOTES {
                    self.truncated = true;
                } else {
                    self.notes.push(nt);
                }
            }
            "end" => {
                let Some(exit) = get_int(&m, "exit")? else {
                    return Err("end has no exit".into());
                };
                let state = get_str(&m, "state")?.unwrap_or_default();
                let state = State::parse(&state).ok_or_else(|| {
                    format!("end state {state:?} is not done, error, idle or blocked")
                })?;
                let kind = match get_str(&m, "kind")? {
                    Some(k) => Some(Kind::parse(&k).ok_or_else(|| format!("unknown kind {k:?}"))?),
                    None => None,
                };
                let e = End {
                    exit,
                    state,
                    kind,
                    expires: get_str(&m, "expires")?,
                    msg: get_str(&m, "msg")?.unwrap_or_default(),
                    outcome: get_map(&m, "outcome")?,
                    t,
                };
                check_end(&e).map_err(|e| e.to_string())?;
                self.end = Some(e);
            }
            _ => {} // a type a later minor version added
        }
        Ok(at)
    }

    /// Removes the record `id` and every record beneath it, with their links
    /// and actions; the empty id clears them all.
    fn clear(&mut self, id: &str) {
        let under = |x: Option<&str>| {
            let x = x.unwrap_or("");
            id.is_empty() || x == id || x.strip_prefix(id).is_some_and(|rest| rest.starts_with('/'))
        };
        self.records.retain(|k, _| !under(Some(k)));
        self.links.retain(|l| !under(l.id.as_deref()));
        self.actions.retain(|a| !under(a.id.as_deref()));
    }
}

/// Parses a line as one JSON object: valid UTF-8, nothing after the object,
/// and no object anywhere in it holding the same key twice.
fn parse_object(line: &[u8]) -> Result<Map<String, Value>, String> {
    let text = std::str::from_utf8(line).map_err(|_| "not valid UTF-8".to_string())?;
    let twice = RefCell::new(None);
    let mut de = serde_json::Deserializer::from_str(text);
    let parsed = Checked { twice: &twice }.deserialize(&mut de);
    if let Some(key) = twice.into_inner() {
        return Err(format!("key {key:?} appears twice"));
    }
    let Ok(Value::Object(m)) = parsed else {
        return Err("not a JSON object".into());
    };
    de.end()
        .map_err(|_| "text after the JSON object".to_string())?;
    Ok(m)
}

/// Reads a JSON value, refusing an object that holds the same key twice,
/// which serde_json would otherwise settle by keeping the last. The first
/// such key goes in `twice`.
#[derive(Clone, Copy)]
struct Checked<'a> {
    twice: &'a RefCell<Option<String>>,
}

impl<'de> DeserializeSeed<'de> for Checked<'_> {
    type Value = Value;

    fn deserialize<D: Deserializer<'de>>(self, d: D) -> Result<Value, D::Error> {
        d.deserialize_any(self)
    }
}

impl<'de> Visitor<'de> for Checked<'_> {
    type Value = Value;

    fn expecting(&self, f: &mut fmt::Formatter) -> fmt::Result {
        f.write_str("a JSON value")
    }
    fn visit_bool<E>(self, v: bool) -> Result<Value, E> {
        Ok(Value::Bool(v))
    }
    fn visit_i64<E>(self, v: i64) -> Result<Value, E> {
        Ok(Value::from(v))
    }
    fn visit_u64<E>(self, v: u64) -> Result<Value, E> {
        Ok(Value::from(v))
    }
    fn visit_f64<E>(self, v: f64) -> Result<Value, E> {
        Ok(Value::from(v))
    }
    fn visit_str<E>(self, v: &str) -> Result<Value, E> {
        Ok(Value::String(v.to_string()))
    }
    fn visit_string<E>(self, v: String) -> Result<Value, E> {
        Ok(Value::String(v))
    }
    fn visit_unit<E>(self) -> Result<Value, E> {
        Ok(Value::Null)
    }
    fn visit_none<E>(self) -> Result<Value, E> {
        Ok(Value::Null)
    }
    fn visit_seq<A: SeqAccess<'de>>(self, mut seq: A) -> Result<Value, A::Error> {
        let mut out = Vec::new();
        while let Some(v) = seq.next_element_seed(self)? {
            out.push(v);
        }
        Ok(Value::Array(out))
    }
    fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Value, A::Error> {
        let mut out = Map::new();
        while let Some(key) = map.next_key::<String>()? {
            if out.contains_key(&key) {
                *self.twice.borrow_mut() = Some(key);
                return Err(de::Error::custom("a key appears twice"));
            }
            let v = map.next_value_seed(self)?;
            out.insert(key, v);
        }
        Ok(Value::Object(out))
    }
}

/// A string key: absent, null or empty is `None`.
fn get_str(m: &Map<String, Value>, key: &str) -> Result<Option<String>, String> {
    match m.get(key) {
        None | Some(Value::Null) => Ok(None),
        Some(Value::String(s)) if s.is_empty() => Ok(None),
        Some(Value::String(s)) => Ok(Some(s.clone())),
        Some(_) => Err(format!("{key:?} has the wrong JSON type, want string")),
    }
}

/// An integer key: absent or null is `None`.
fn get_int(m: &Map<String, Value>, key: &str) -> Result<Option<i64>, String> {
    match m.get(key) {
        None | Some(Value::Null) => Ok(None),
        Some(v) => v
            .as_i64()
            .map(Some)
            .ok_or_else(|| format!("{key:?} has the wrong JSON type, want int")),
    }
}

fn get_map(m: &Map<String, Value>, key: &str) -> Result<BTreeMap<String, Value>, String> {
    match m.get(key) {
        None | Some(Value::Null) => Ok(BTreeMap::new()),
        Some(Value::Object(o)) => Ok(o.iter().map(|(k, v)| (k.clone(), v.clone())).collect()),
        Some(_) => Err(format!("{key:?} has the wrong JSON type, want object")),
    }
}

fn get_str_map(m: &Map<String, Value>, key: &str) -> Result<BTreeMap<String, String>, String> {
    let mut out = BTreeMap::new();
    for (k, v) in get_map(m, key)? {
        match v {
            Value::String(s) => {
                out.insert(k, s);
            }
            Value::Null => {}
            _ => {
                return Err(format!(
                    "{:?} has the wrong JSON type, want string",
                    format!("{key}.{k}")
                ))
            }
        }
    }
    Ok(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_read_error_leaves_its_cause_to_source() {
        let e = ReadError::Io(io::Error::new(io::ErrorKind::PermissionDenied, "x"));
        assert_eq!(e.to_string(), "statusfeed: reading the feed failed");
        let cause = std::error::Error::source(&e).map(|c| c.to_string());
        assert_eq!(cause.as_deref(), Some("x"));
    }

    #[test]
    fn every_read_error_message_starts_with_statusfeed() {
        for (e, want) in [
            (
                ReadError::NotFeed("x".into()),
                "statusfeed: not a status feed: x",
            ),
            (ReadError::Refused("y"), "statusfeed: refused to open: y"),
            (
                ReadError::Io(io::Error::other("z")),
                "statusfeed: reading the feed failed",
            ),
        ] {
            assert_eq!(e.to_string(), want);
        }
    }

    const RUN: &str = r#"{"type":"run","t":"2026-12-14T15:02:03.120Z","feed":"1.0","run":"r1","app":"shipit","pid":1}"#;

    #[test]
    fn a_long_line_is_skipped_without_holding_it() {
        let body = format!(
            "{RUN}\n{}\n{}\n",
            "x".repeat(MAX_LINE * 4),
            r#"{"type":"status","t":"2026-12-14T15:02:04Z","state":"working"}"#
        );
        let feed = read(body.as_bytes()).unwrap();
        assert_eq!(
            feed.ignored.iter().map(|p| p.line).collect::<Vec<_>>(),
            vec![2]
        );
        assert_eq!(feed.records.len(), 1);
        let feed = read(format!("{RUN}\n{}", "x".repeat(MAX_LINE * 2)).as_bytes()).unwrap();
        assert!(feed.partial);
    }

    #[test]
    fn duplicate_keys_and_trailing_text_are_refused() {
        assert_eq!(
            parse_object(br#"{"a":1,"a":2}"#).unwrap_err(),
            r#"key "a" appears twice"#
        );
        assert!(parse_object(br#"{"o":{"k":1,"k":2}}"#).is_err());
        assert_eq!(
            parse_object(br#"{"a":1} x"#).unwrap_err(),
            "text after the JSON object"
        );
        assert_eq!(
            parse_object(b"{\"a\":\"\xff\"}").unwrap_err(),
            "not valid UTF-8"
        );
        assert!(parse_object(br#"{"a":1}   "#).is_ok());
    }

    #[test]
    fn errors_quote_keys_from_the_feed() {
        let line = "{\"type\":\"run\",\"t\":\"2026-12-14T15:02:03.120Z\",\"feed\":\"1.0\",\"run\":\"r1\",\"app\":\"x\",\"pid\":1,\"origin\":{\"A\\u001b]0;x\\u0007\":5}}\n";
        let err = read(line.as_bytes()).unwrap_err().to_string();
        assert!(!err.contains('\u{1b}'), "{err:?}");
    }
}
