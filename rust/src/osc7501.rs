//! OSC 7501 (Program Status Protocol) reports, which tell a terminal what a
//! program is doing: <https://www.superlogical.com/rex/docs/build/program-status>
//! (revision 0.4). The id grammar, text limits and cleaning here are the ones
//! the feed reuses.

use std::fmt::Write as _;

use crate::rules::{Invalid, Rule};

/// Longest decoded `msg`, in bytes.
pub const MAX_MSG: usize = 2048;
/// Longest decoded `title`, in bytes.
pub const MAX_TITLE: usize = 192;
/// Longest record id, in bytes.
pub const MAX_ID: usize = 128;
/// Most segments in a record id.
pub const MAX_DEPTH: usize = 8;

/// A record's state; `Clear` removes records instead.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum State {
    Idle,
    Working,
    Done,
    Blocked,
    Error,
    Clear,
}

impl State {
    pub fn as_str(self) -> &'static str {
        match self {
            State::Idle => "idle",
            State::Working => "working",
            State::Done => "done",
            State::Blocked => "blocked",
            State::Error => "error",
            State::Clear => "clear",
        }
    }
}

/// What a blocked record waits on.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Kind {
    Permission,
    Question,
    Auth,
}

impl Kind {
    pub fn as_str(self) -> &'static str {
        match self {
            Kind::Permission => "permission",
            Kind::Question => "question",
            Kind::Auth => "auth",
        }
    }
}

/// One report. Each replaces its record completely, so `app` and `title` go
/// in every one. An empty `id` addresses the root record.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Report {
    pub state: State,
    pub id: String,
    pub kind: Option<Kind>,
    pub progress: Option<u8>,
    pub app: String,
    pub title: String,
    pub msg: String,
}

impl Report {
    /// A report of `state` for the root record, with nothing else set.
    pub fn new(state: State) -> Self {
        Report {
            state,
            id: String::new(),
            kind: None,
            progress: None,
            app: String::new(),
            title: String::new(),
            msg: String::new(),
        }
    }
}

/// Builds the escape sequence for `r`, terminated with ST. Title and msg are
/// cleaned to one line within the protocol's limits.
pub fn encode(r: &Report) -> Result<String, Invalid> {
    if !r.id.is_empty() && !valid_id(&r.id) {
        return Err(Invalid::new(Rule::Id, format!("osc7501: id {:?} is not slash-joined [A-Za-z0-9_.+-]{{1,32}} segments within {MAX_ID} bytes and {MAX_DEPTH} levels", r.id)));
    }
    if r.state == State::Clear {
        // The record check's list differs on purpose: a record has done,
        // total and unit and no app.
        let extra = [
            (r.kind.is_some(), Rule::Kind),
            (r.progress.is_some(), Rule::Progress),
            (!r.app.is_empty(), Rule::App),
            (!r.title.is_empty(), Rule::Title),
            (!r.msg.is_empty(), Rule::Msg),
        ];
        if let Some(&(_, rule)) = extra.iter().find(|(set, _)| *set) {
            return Err(Invalid::new(rule, "osc7501: clear takes only an id"));
        }
    }
    if r.kind.is_some() && r.state != State::Blocked {
        return Err(Invalid::new(
            Rule::Kind,
            format!("osc7501: kind goes with blocked, not {}", r.state.as_str()),
        ));
    }
    if let Some(p) = r.progress {
        if r.state != State::Working && r.state != State::Blocked {
            return Err(Invalid::new(
                Rule::Progress,
                format!(
                    "osc7501: progress goes with working or blocked, not {}",
                    r.state.as_str()
                ),
            ));
        }
        if p > 100 {
            return Err(Invalid::new(
                Rule::Progress,
                format!("osc7501: progress {p} is outside 0 to 100"),
            ));
        }
    }
    if !r.app.is_empty() && !valid_name(&r.app) {
        return Err(Invalid::new(
            Rule::App,
            format!(
                "osc7501: app {:?} is outside [A-Za-z0-9_.+-]{{1,32}}",
                r.app
            ),
        ));
    }
    let mut b = String::from("\x1b]7501;state=");
    b.push_str(r.state.as_str());
    let mut pair = |key: &str, value: &str| {
        if !value.is_empty() {
            let _ = write!(b, ":{key}={value}");
        }
    };
    pair("id", &r.id);
    pair("kind", r.kind.map(Kind::as_str).unwrap_or(""));
    pair(
        "progress",
        &r.progress.map(|p| p.to_string()).unwrap_or_default(),
    );
    pair("app", &r.app);
    pair("title", &text(&r.title, MAX_TITLE));
    pair("msg", &text(&r.msg, MAX_MSG));
    b.push_str("\x1b\\");
    Ok(b)
}

/// Whether `id` is a record id: slash-joined segments of `[A-Za-z0-9_.+-]{1,32}`,
/// at most [`MAX_ID`] bytes and [`MAX_DEPTH`] segments. The empty id, the root
/// record, is valid.
pub fn valid_id(id: &str) -> bool {
    if id.is_empty() {
        return true;
    }
    id.len() <= MAX_ID && id.split('/').count() <= MAX_DEPTH && id.split('/').all(valid_name)
}

/// Whether `s` fits the app and id-segment grammar, `[A-Za-z0-9_.+-]{1,32}`.
pub fn valid_name(s: &str) -> bool {
    !s.is_empty()
        && s.len() <= 32
        && s.bytes()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, b'_' | b'.' | b'+' | b'-'))
}

/// A C0 or C1 control character, which no decoded text may hold.
pub fn control(c: char) -> bool {
    (c as u32) < 0x20 || (0x7f..=0x9f).contains(&(c as u32))
}

/// A bidirectional embedding, override or isolate control, which can make
/// displayed text read differently from its bytes.
pub fn bidi(c: char) -> bool {
    matches!(c as u32, 0x202a..=0x202e | 0x2066..=0x2069)
}

/// `s` as one line of at most `limit` bytes: control characters become
/// spaces, bidirectional controls are dropped, whitespace collapses, and text
/// over the limit is cut at a character boundary to end in an ellipsis.
pub fn clean(s: &str, limit: usize) -> String {
    let mapped: String = s
        .chars()
        .filter(|&c| !bidi(c))
        .map(|c| if control(c) { ' ' } else { c })
        .collect();
    cut(
        &mapped.split_whitespace().collect::<Vec<_>>().join(" "),
        limit,
    )
}

/// `s` shortened to at most `limit` bytes at a character boundary, ending in
/// an ellipsis when it cuts.
pub fn cut(s: &str, limit: usize) -> String {
    if s.len() <= limit {
        return s.to_string();
    }
    const ELLIPSIS: &str = "…";
    let mut n = limit.saturating_sub(ELLIPSIS.len());
    while n > 0 && !s.is_char_boundary(n) {
        n -= 1;
    }
    format!("{}{ELLIPSIS}", &s[..n])
}

fn text(s: &str, limit: usize) -> String {
    let s = clean(s, limit);
    if s.is_empty() {
        return s;
    }
    base64(s.as_bytes())
}

fn base64(data: &[u8]) -> String {
    const A: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    let mut out = String::with_capacity(data.len().div_ceil(3) * 4);
    for chunk in data.chunks(3) {
        let b = [
            chunk[0],
            *chunk.get(1).unwrap_or(&0),
            *chunk.get(2).unwrap_or(&0),
        ];
        let n = (u32::from(b[0]) << 16) | (u32::from(b[1]) << 8) | u32::from(b[2]);
        for i in 0..4 {
            if i <= chunk.len() {
                out.push(A[(n >> (18 - 6 * i) & 63) as usize] as char);
            } else {
                out.push('=');
            }
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn encodes_reports() {
        let mut r = Report::new(State::Working);
        r.app = "shipit".into();
        assert_eq!(
            encode(&r).unwrap(),
            "\x1b]7501;state=working:app=shipit\x1b\\"
        );
        let r = Report {
            state: State::Working,
            id: "deploy/us-east".into(),
            kind: None,
            progress: Some(40),
            app: "shipit".into(),
            title: "Deploy".into(),
            msg: "Rolling\nout".into(),
        };
        assert_eq!(encode(&r).unwrap(), "\x1b]7501;state=working:id=deploy/us-east:progress=40:app=shipit:title=RGVwbG95:msg=Um9sbGluZyBvdXQ=\x1b\\");
        let mut r = Report::new(State::Blocked);
        r.kind = Some(Kind::Permission);
        r.app = "shipit".into();
        assert_eq!(
            encode(&r).unwrap(),
            "\x1b]7501;state=blocked:kind=permission:app=shipit\x1b\\"
        );
        let mut r = Report::new(State::Clear);
        r.id = "deploy".into();
        assert_eq!(encode(&r).unwrap(), "\x1b]7501;state=clear:id=deploy\x1b\\");
    }

    #[test]
    fn refuses_bad_reports() {
        let bad = [
            Report {
                kind: Some(Kind::Auth),
                ..Report::new(State::Working)
            },
            Report {
                progress: Some(101),
                ..Report::new(State::Working)
            },
            Report {
                progress: Some(1),
                ..Report::new(State::Done)
            },
            Report {
                msg: "bye".into(),
                ..Report::new(State::Clear)
            },
            Report {
                app: "ship it".into(),
                ..Report::new(State::Working)
            },
            Report {
                id: "a//b".into(),
                ..Report::new(State::Working)
            },
            Report {
                id: "a/".repeat(8) + "a",
                ..Report::new(State::Working)
            },
        ];
        for r in bad {
            assert!(encode(&r).is_err(), "{r:?}");
        }
    }

    #[test]
    fn each_refusal_names_the_field_that_broke_it() {
        let working = Report::new(State::Working);
        let clear = Report::new(State::Clear);
        let cases = [
            (
                Report {
                    id: "a//b".into(),
                    ..working.clone()
                },
                Rule::Id,
            ),
            (
                Report {
                    kind: Some(Kind::Auth),
                    ..clear.clone()
                },
                Rule::Kind,
            ),
            (
                Report {
                    progress: Some(5),
                    ..clear.clone()
                },
                Rule::Progress,
            ),
            (
                Report {
                    app: "x".into(),
                    ..clear.clone()
                },
                Rule::App,
            ),
            (
                Report {
                    title: "t".into(),
                    ..clear.clone()
                },
                Rule::Title,
            ),
            (
                Report {
                    msg: "m".into(),
                    ..clear.clone()
                },
                Rule::Msg,
            ),
            (
                Report {
                    kind: Some(Kind::Auth),
                    ..working.clone()
                },
                Rule::Kind,
            ),
            (
                Report {
                    progress: Some(5),
                    ..Report::new(State::Done)
                },
                Rule::Progress,
            ),
            (
                Report {
                    progress: Some(101),
                    ..working.clone()
                },
                Rule::Progress,
            ),
            (
                Report {
                    app: "ship it".into(),
                    ..working.clone()
                },
                Rule::App,
            ),
        ];
        for (r, rule) in cases {
            let e = encode(&r).unwrap_err();
            assert_eq!(e.rule(), rule, "{r:?}: {e}");
            assert!(e.to_string().starts_with("osc7501: "), "{e}");
        }
    }

    #[test]
    fn base64_matches_the_standard_alphabet() {
        assert_eq!(base64(b""), "");
        assert_eq!(base64(b"f"), "Zg==");
        assert_eq!(base64(b"fo"), "Zm8=");
        assert_eq!(base64(b"foo"), "Zm9v");
        assert_eq!(base64("é".as_bytes()), "w6k=");
    }

    #[test]
    fn cleans_and_cuts() {
        assert_eq!(clean("  a \u{7}b\u{202e}c\n d ", 100), "a bc d");
        let long = "é".repeat(200);
        let c = clean(&long, MAX_TITLE);
        assert!(c.len() <= MAX_TITLE && c.ends_with('…'));
    }
}
