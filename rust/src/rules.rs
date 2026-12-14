//! The rules SPEC.md states. The writer cleans text and then calls them; the
//! reader calls them on every line, so the two cannot disagree. Record ids,
//! app names and text cleaning come from `osc7501`.

use std::collections::BTreeMap;

use serde_json::Value;

use crate::osc7501::{bidi, control, valid_id, valid_name};
use crate::*;

pub(crate) fn valid_run_id(id: &str) -> bool {
    let b = id.as_bytes();
    !b.is_empty()
        && b.len() <= 64
        && b[0] != b'.'
        && b.iter()
            .all(|&c| c.is_ascii_alphanumeric() || matches!(c, b'_' | b'.' | b'-'))
}

fn valid_rel(s: &str) -> bool {
    !s.is_empty()
        && s.len() <= 32
        && s.bytes()
            .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || matches!(c, b'_' | b'-'))
}

fn valid_outcome_key(s: &str) -> bool {
    !s.is_empty()
        && s.len() <= 32
        && s.bytes()
            .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == b'_')
}

fn valid_origin_key(s: &str) -> bool {
    let b = s.as_bytes();
    !b.is_empty()
        && b.len() <= 64
        && b[0].is_ascii_uppercase()
        && b.iter()
            .all(|&c| c.is_ascii_uppercase() || c.is_ascii_digit() || c == b'_')
}

fn valid_feed_version(s: &str) -> Option<&str> {
    let (major, minor) = s.split_once('.')?;
    let digits = |x: &str| !x.is_empty() && x.bytes().all(|c| c.is_ascii_digit());
    (digits(major) && digits(minor)).then_some(major)
}

/// Whether `s` is valid for a string field of `limit` bytes: no control
/// characters (line feeds and tabs allowed when `multiline`) and no
/// bidirectional controls.
pub(crate) fn text_ok(s: &str, limit: usize, multiline: bool) -> bool {
    s.len() <= limit
        && s.chars()
            .all(|c| (multiline && (c == '\n' || c == '\t')) || !(control(c) || bidi(c)))
}

/// `text_ok` for a command or URL a user may run or open: no invisible
/// format characters at all, so what is shown is what runs.
pub(crate) fn command_ok(s: &str, limit: usize) -> bool {
    text_ok(s, limit, false) && !s.chars().any(format_char)
}

/// Unicode general category Cf (format characters), copied from Unicode
/// 17.0.0 as Go's unicode package gives it. testdata/unicode-cf.txt holds the
/// same ranges; a test in each language checks its side against that file.
fn format_char(c: char) -> bool {
    matches!(c as u32,
        0x00AD | 0x0600..=0x0605 | 0x061C | 0x06DD | 0x070F | 0x0890..=0x0891 | 0x08E2 | 0x180E
        | 0x200B..=0x200F | 0x202A..=0x202E | 0x2060..=0x2064 | 0x2066..=0x206F | 0xFEFF
        | 0xFFF9..=0xFFFB | 0x110BD | 0x110CD | 0x13430..=0x1343F | 0x1BCA0..=0x1BCA3
        | 0x1D173..=0x1D17A | 0xE0001 | 0xE0020..=0xE007F)
}

/// Whether `u` is an absolute http or https URL within the length limit,
/// with no control, bidirectional or invisible characters.
pub(crate) fn valid_url(u: &str) -> bool {
    if u.is_empty() || !command_ok(u, MAX_URL) {
        return false;
    }
    let Some((scheme, rest)) = u.split_once("://") else {
        return false;
    };
    if !scheme.eq_ignore_ascii_case("https") && !scheme.eq_ignore_ascii_case("http") {
        return false;
    }
    let authority = rest.split(['/', '?', '#']).next().unwrap_or("");
    let host = authority.rsplit('@').next().unwrap_or("");
    let host = if host.starts_with('[') {
        host.split(']').next().unwrap_or("").trim_start_matches('[')
    } else {
        host.split(':').next().unwrap_or("")
    };
    !host.is_empty() && !host.contains(' ')
}

fn opt_text_ok(s: &Option<String>, limit: usize) -> bool {
    s.as_deref().is_none_or(|s| text_ok(s, limit, false))
}

pub(crate) fn check_run(r: &RunInfo) -> Result<(), String> {
    let Some(major) = valid_feed_version(&r.feed) else {
        return Err(format!("feed {:?} is not MAJOR.MINOR", r.feed));
    };
    if major != VERSION.split('.').next().unwrap_or("") {
        return Err(format!(
            "feed major version {major} is not one this reader knows"
        ));
    }
    if !valid_run_id(&r.run) {
        return Err(format!("run {:?} is not a run id", r.run));
    }
    if !valid_name(&r.app) {
        return Err(format!(
            "app {:?} is outside [A-Za-z0-9_.+-]{{1,32}}",
            r.app
        ));
    }
    if r.pid <= 0 {
        return Err("pid is missing".into());
    }
    if let Some(p) = &r.parent {
        if !valid_run_id(p) {
            return Err(format!("parent {p:?} is not a run id"));
        }
    }
    if !opt_text_ok(&r.boot, MAX_IDENTITY) || !opt_text_ok(&r.pidns, MAX_IDENTITY) {
        return Err("boot or pidns is over its limit or holds control characters".into());
    }
    if !opt_text_ok(&r.title, MAX_TITLE) || !opt_text_ok(&r.version, MAX_VERSION) {
        return Err("title or version is over its limit or holds control characters".into());
    }
    for (k, v) in &r.origin {
        if !valid_origin_key(k) {
            return Err(format!(
                "origin key {k:?} is not an environment variable name"
            ));
        }
        if !text_ok(v, MAX_ORIGIN, false) {
            return Err(format!(
                "origin {k} is over its limit or holds control characters"
            ));
        }
    }
    Ok(())
}

pub(crate) fn check_id(id: &Option<String>) -> Result<(), String> {
    match id {
        Some(id) if !valid_id(id) => Err(format!("id {id:?} is not a record id")),
        _ => Ok(()),
    }
}

pub(crate) fn check_record(r: &Record) -> Result<(), String> {
    check_id(&r.id)?;
    if r.state == State::Clear {
        if r.kind.is_some()
            || r.progress.is_some()
            || r.done.is_some()
            || r.total.is_some()
            || r.unit.is_some()
            || r.title.is_some()
            || r.msg.is_some()
        {
            return Err("clear takes only an id".into());
        }
        return Ok(());
    }
    check_kind(r.state, r.kind)?;
    let active = matches!(r.state, State::Working | State::Blocked);
    if let Some(p) = r.progress {
        if !active {
            return Err(format!(
                "progress goes with working or blocked, not {}",
                r.state.as_str()
            ));
        }
        if !(0..=100).contains(&p) {
            return Err(format!("progress {p} is outside 0 to 100"));
        }
    }
    match (r.done, r.total) {
        (Some(_), None) | (None, Some(_)) => return Err("done and total go together".into()),
        (Some(done), Some(total)) => {
            if !active {
                return Err(format!(
                    "done and total go with working or blocked, not {}",
                    r.state.as_str()
                ));
            }
            if total <= 0 || done < 0 || done > total {
                return Err(format!("done {done} of total {total} is out of range"));
            }
        }
        (None, None) => {
            if r.unit.is_some() {
                return Err("unit goes with done and total".into());
            }
        }
    }
    if !opt_text_ok(&r.title, MAX_TITLE)
        || !opt_text_ok(&r.msg, MAX_MSG)
        || !opt_text_ok(&r.unit, MAX_UNIT)
    {
        return Err("title, msg or unit is over its limit or holds control characters".into());
    }
    Ok(())
}

pub(crate) fn check_link(l: &Link) -> Result<(), String> {
    check_id(&l.id)?;
    if let Some(rel) = &l.rel {
        if !valid_rel(rel) {
            return Err(format!("rel {rel:?} is outside [a-z0-9_-]{{1,32}}"));
        }
    }
    if l.label.is_empty() || !text_ok(&l.label, MAX_TITLE, false) {
        return Err("label is missing, over its limit or holds control characters".into());
    }
    if !valid_url(&l.url) {
        return Err("url is not an absolute http or https URL".into());
    }
    Ok(())
}

pub(crate) fn check_action(a: &Action) -> Result<(), String> {
    check_id(&a.id)?;
    if a.label.is_empty() || !text_ok(&a.label, MAX_TITLE, false) {
        return Err("label is missing, over its limit or holds control characters".into());
    }
    match (&a.command, &a.url) {
        (None, None) => return Err("an action needs a command or a url".into()),
        (Some(c), _) if !command_ok(c, MAX_COMMAND) => {
            return Err("command is not one line within its limit, or holds control, bidirectional or invisible characters".into())
        }
        (_, Some(u)) if !valid_url(u) => return Err("url is not an absolute http or https URL".into()),
        _ => {}
    }
    Ok(())
}

pub(crate) fn check_note(n: &Note) -> Result<(), String> {
    check_id(&n.id)?;
    if n.msg.is_empty() || !text_ok(&n.msg, MAX_MSG, false) {
        return Err("msg is missing, over its limit or holds control characters".into());
    }
    if !n
        .detail
        .as_deref()
        .is_none_or(|d| text_ok(d, MAX_DETAIL, true))
        || !opt_text_ok(&n.file, MAX_FILE)
    {
        return Err("detail or file is over its limit or holds control characters".into());
    }
    if n.line.is_some_and(|l| l < 1) {
        return Err("line is below 1".into());
    }
    Ok(())
}

/// The rule records and ends share: a kind goes with blocked only. (An
/// unknown kind never reaches here: the reader refuses it while parsing.)
pub(crate) fn check_kind(state: State, kind: Option<Kind>) -> Result<(), String> {
    match kind {
        Some(_) if state != State::Blocked => {
            Err(format!("kind goes with blocked, not {}", state.as_str()))
        }
        _ => Ok(()),
    }
}

pub(crate) fn check_end(e: &End) -> Result<(), String> {
    if !matches!(
        e.state,
        State::Done | State::Error | State::Idle | State::Blocked
    ) {
        return Err(format!(
            "end state {:?} is not done, error, idle or blocked",
            e.state.as_str()
        ));
    }
    check_kind(e.state, e.kind)?;
    if let Some(x) = &e.expires {
        if e.state != State::Blocked {
            return Err(format!(
                "expires goes with blocked, not {}",
                e.state.as_str()
            ));
        }
        if chrono::DateTime::parse_from_rfc3339(x).is_err() {
            return Err(format!("expires {x:?} is not an RFC 3339 time"));
        }
    }
    if e.msg.is_empty() || !text_ok(&e.msg, MAX_MSG, false) {
        return Err("msg is missing, over its limit or holds control characters".into());
    }
    check_outcome(&e.outcome)
}

pub(crate) fn check_outcome(o: &BTreeMap<String, Value>) -> Result<(), String> {
    if o.len() > MAX_OUTCOME {
        return Err(format!("outcome has {} keys, over {MAX_OUTCOME}", o.len()));
    }
    for (k, v) in o {
        if !valid_outcome_key(k) {
            return Err(format!("outcome key {k:?} is outside [a-z0-9_]{{1,32}}"));
        }
        match v {
            Value::String(s) if !text_ok(s, MAX_SCALAR, false) => {
                return Err(format!(
                    "outcome {k} is over {MAX_SCALAR} bytes or holds control characters"
                ))
            }
            Value::String(_) | Value::Bool(_) => {}
            Value::Number(n) if n.as_f64().is_some_and(f64::is_finite) => {}
            Value::Number(_) => return Err(format!("outcome {k} is not a finite number")),
            _ => return Err(format!("outcome {k} is not a string, number or boolean")),
        }
    }
    Ok(())
}

/// `s` cleaned for a note's detail: control characters but line feeds and
/// tabs become spaces, bidirectional controls are dropped, the ends are
/// trimmed and the spacing is kept.
pub(crate) fn clean_detail(s: &str, limit: usize) -> String {
    let mapped: String = s
        .chars()
        .filter(|&c| !bidi(c))
        .map(|c| {
            if c != '\n' && c != '\t' && control(c) {
                ' '
            } else {
                c
            }
        })
        .collect();
    osc7501::cut(mapped.trim(), limit)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn format_characters_match_the_table() {
        let path = concat!(env!("CARGO_MANIFEST_DIR"), "/../testdata/unicode-cf.txt");
        let table = std::fs::read_to_string(path).unwrap();
        let ranges: Vec<(u32, u32)> = table
            .lines()
            .filter(|l| !l.is_empty() && !l.starts_with('#'))
            .map(|l| {
                let (lo, hi) = l.split_once("..").unwrap();
                (
                    u32::from_str_radix(lo, 16).unwrap(),
                    u32::from_str_radix(hi, 16).unwrap(),
                )
            })
            .collect();
        assert!(!ranges.is_empty());
        for c in (0..=0x10FFFF).filter_map(char::from_u32) {
            let listed = ranges
                .iter()
                .any(|&(lo, hi)| (lo..=hi).contains(&(c as u32)));
            assert_eq!(format_char(c), listed, "U+{:04X}", c as u32);
        }
    }

    #[test]
    fn grammars() {
        assert!(valid_run_id("20261214T150203Z-shipit-48211-a1b2"));
        assert!(!valid_run_id(".hidden") && !valid_run_id("a b") && !valid_run_id(&"a".repeat(65)));
        assert!(valid_url("https://example.com/x") && valid_url("HTTP://user@host:80/p?q#f"));
        assert!(
            !valid_url("ftp://example.com")
                && !valid_url("https:///nohost")
                && !valid_url("https://example.com/\u{200b}x")
        );
        assert_eq!(valid_feed_version("1.0"), Some("1"));
        assert_eq!(valid_feed_version("1.x"), None);
        assert!(valid_origin_key("TRACEPARENT") && !valid_origin_key("A\u{1b}"));
    }

    #[test]
    fn detail_keeps_its_spacing() {
        assert_eq!(
            clean_detail("  a  b\n\tc\u{7}d  ", MAX_DETAIL),
            "a  b\n\tc d"
        );
        assert_eq!(osc7501::clean("  a  b\n\tc  ", MAX_MSG), "a b c");
    }

    #[test]
    fn outcomes_refuse_non_finite_numbers() {
        let mut o = BTreeMap::new();
        o.insert("ratio".to_string(), serde_json::json!(0.5));
        assert!(check_outcome(&o).is_ok());
        // serde_json cannot hold NaN in a Value; a writer passing f64::NAN
        // gets Value::Null from From<f64>, which is not a scalar.
        o.insert("bad".to_string(), Value::from(f64::NAN));
        assert!(check_outcome(&o).is_err());
    }
}
