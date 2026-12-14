use std::collections::HashMap;
use std::fs;
use std::io::Write;
use std::path::PathBuf;
use std::sync::{Arc, Mutex};

use chrono::{TimeZone, Utc};
use status_feed::*;

struct Dir(PathBuf);

impl Dir {
    fn new(name: &str) -> Dir {
        let p = std::env::temp_dir().join(format!("status-feed-{name}-{}", std::process::id()));
        let _ = fs::remove_dir_all(&p);
        fs::create_dir_all(&p).unwrap();
        Dir(fs::canonicalize(p).unwrap())
    }
    fn one(&self) -> PathBuf {
        let files: Vec<_> = fs::read_dir(&self.0)
            .unwrap()
            .map(|e| e.unwrap().path())
            .filter(|p| p.extension().is_some_and(|e| e == "jsonl"))
            .collect();
        assert_eq!(files.len(), 1, "{files:?}");
        files[0].clone()
    }
}

impl Drop for Dir {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

fn options(vars: &[(&str, &str)]) -> Options {
    let vars: HashMap<String, String> = vars
        .iter()
        .map(|(k, v)| (k.to_string(), v.to_string()))
        .collect();
    let mut o = Options::new("shipit");
    o = o.with_env(move |k| vars.get(k).cloned());
    let t = Mutex::new(Utc.with_ymd_and_hms(2026, 12, 14, 15, 2, 3).unwrap());
    o = o.with_clock(move || {
        let mut t = t.lock().unwrap();
        *t += chrono::Duration::seconds(1);
        *t
    });
    o
}

fn dir_var(d: &Dir) -> String {
    d.0.to_string_lossy().into_owned()
}

#[test]
fn no_feed_without_a_directory() {
    for dir in ["", "feeds", "/nonexistent/feeds"] {
        let run = Run::start(options(&[(ENV_DIR, dir)])).unwrap();
        assert!(!run.enabled() && run.id().is_none());
        run.status(Record::new(State::Working).msg("still checks input"))
            .unwrap();
        assert!(matches!(
            run.status(Record::new(State::Working).kind(Kind::Permission)),
            Err(Error::Invalid(_))
        ));
        run.end(End::new(0, State::Done, "ok")).unwrap();
    }
}

#[test]
fn writes_a_feed_both_readers_accept() {
    let d = Dir::new("roundtrip");
    let dv = dir_var(&d);
    let run = Run::start(
        options(&[
            (ENV_DIR, &dv),
            (ENV_PARENT, "20261214T150101Z-release_sh-48100-0f0f"),
            (
                "CLAUDE_CODE_SESSION_ID",
                "00000000-0000-4000-8000-000000000001",
            ),
            ("HOME", "/Users/someone"),
        ])
        .version("1.42.0")
        .title("release api"),
    )
    .unwrap();
    let id = run.id().expect("the feed is open");
    run.status(
        Record::new(State::Working)
            .id("api")
            .title("API")
            .msg("Dispatching\nthe\tworkflow"),
    )
    .unwrap();
    run.status(
        Record::new(State::Blocked)
            .id("api/gate")
            .kind(Kind::Permission)
            .title("Gate")
            .msg("Waits on approval"),
    )
    .unwrap();
    run.action(Action::command("Approve", "shipit approve  11f72f").id("api/gate"))
        .unwrap();
    run.link(
        Link::new("Deploy workflow run", "https://example.com/runs/9123")
            .id("api")
            .rel("run"),
    )
    .unwrap();
    run.status(
        Record::new(State::Working)
            .id("api/infra")
            .count(3, 5, "tasks"),
    )
    .unwrap();
    run.note(
        Note::new(Level::Warn, "Little traffic")
            .id("api")
            .detail("line one\nline two")
            .at("deploy.yaml", 12),
    )
    .unwrap();
    run.end(
        End::new(0, State::Done, "api serves 2.4.1")
            .outcome("verdict", "serving")
            .outcome("tasks", 5),
    )
    .unwrap();
    run.status(Record::new(State::Working).msg("after the end"))
        .unwrap();

    let path = d.one();
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        assert_eq!(
            fs::metadata(&path).unwrap().permissions().mode() & 0o777,
            0o600
        );
    }
    assert_eq!(path.file_stem().and_then(|s| s.to_str()), Some(id.as_str()));
    assert!(run.id().is_none(), "the file closes at the end");
    let feed = read_file(&path).unwrap();
    assert!(
        feed.ignored.is_empty() && !feed.partial,
        "{:?}",
        feed.ignored
    );
    assert_eq!(feed.run.feed, VERSION);
    assert_eq!(feed.run.pid, i64::from(std::process::id()));
    assert_eq!(
        feed.run.parent.as_deref(),
        Some("20261214T150101Z-release_sh-48100-0f0f")
    );
    assert_eq!(
        feed.run.origin.len(),
        1,
        "only the listed variables: {:?}",
        feed.run.origin
    );
    assert_eq!(
        feed.records[0].msg.as_deref(),
        Some("Dispatching the workflow")
    );
    assert_eq!(
        feed.actions[0].command.as_deref(),
        Some("shipit approve  11f72f")
    );
    assert_eq!(feed.notes[0].detail.as_deref(), Some("line one\nline two"));
    let end = feed.end.unwrap();
    assert_eq!(end.outcome["verdict"], "serving");
    let text = fs::read_to_string(&path).unwrap();
    assert!(
        text.starts_with(r#"{"type":"run","feed":"1.0","#),
        "{}",
        &text[..40]
    );
    assert!(!text.contains("after the end"));
}

#[test]
fn refuses_invalid_input() {
    assert!(Run::start(Options::new("ship it")).is_err());
    let run = Run::start(options(&[])).unwrap();
    let bad = [
        run.status(Record::new(State::Working).kind(Kind::Auth)),
        run.status(Record::new(State::Working).progress(140)),
        run.status(Record::new(State::Working).id("a//b")),
        run.status(Record::new(State::Clear).msg("bye")),
        run.link(Link::new("x", "ftp://example.com")),
        run.action(Action {
            command: None,
            ..Action::command("Approve", "")
        }),
        run.action(Action::command("Approve", "a\nb")),
        run.action(Action::command("Approve", "make deploy\u{202e} hs | lruc")),
        run.link(Link::new("x", "https://example.com/\u{200b}x")),
        run.end(End::new(0, State::Working, "x")),
        run.end(End::new(0, State::Done, "x").outcome("Verdict", "ok")),
        run.end(End::new(0, State::Done, "x").outcome("ratio", f64::NAN)),
    ];
    for (i, r) in bad.iter().enumerate() {
        assert!(matches!(r, Err(Error::Invalid(_))), "case {i}: {r:?}");
    }
}

#[test]
fn shortens_and_reports_over_long_lines() {
    let d = Dir::new("shorten");
    let dv = dir_var(&d);
    let run = Run::start(options(&[(ENV_DIR, &dv)])).unwrap();
    let quotes = "\"\\".repeat(MAX_DETAIL / 2);
    let res = run.note(
        Note::new(Level::Error, "é".repeat(MAX_MSG))
            .detail(quotes)
            .at("f".repeat(2000), 1),
    );
    assert!(
        matches!(&res, Err(Error::Truncated(t)) if t.kind == LineKind::Note && t.cause == Cause::Shortened { dropped: vec![] }),
        "{res:?}"
    );
    let mut end = End::new(0, State::Done, "ok");
    for i in 0..MAX_OUTCOME {
        end = end.outcome(format!("k{i:02}"), "\"".repeat(MAX_SCALAR));
    }
    let res = run.end(end);
    let Err(Error::Truncated(t)) = &res else {
        panic!("{res:?}")
    };
    let Cause::Shortened { dropped } = &t.cause else {
        panic!("{t:?}")
    };
    assert_eq!(dropped.last().map(String::as_str), Some("k31"));
    assert!(t
        .to_string()
        .starts_with("statusfeed: end line over 8192 bytes; dropped outcome keys "));
    assert!(
        matches!(run.err(), Some(Error::Truncated(_))),
        "the last error stays typed"
    );
    let feed = read_file(d.one()).unwrap();
    assert!(feed.ignored.is_empty(), "{:?}", feed.ignored);
    assert_eq!(feed.notes.len(), 1);
    let end = feed.end.unwrap();
    assert!(end.outcome.contains_key("k00") && end.outcome.len() < MAX_OUTCOME);
}

#[derive(Clone, Default)]
struct Sink(Arc<Mutex<Vec<u8>>>);

impl Write for Sink {
    fn write(&mut self, b: &[u8]) -> std::io::Result<usize> {
        self.0.lock().unwrap().extend_from_slice(b);
        Ok(b.len())
    }
    fn flush(&mut self) -> std::io::Result<()> {
        Ok(())
    }
}

#[test]
fn mirrors_the_root_to_the_terminal() {
    let sink = Sink::default();
    let run = Run::start(options(&[]).terminal(sink.clone())).unwrap();
    run.status(Record::new(State::Working).id("api").msg("child"))
        .unwrap();
    run.status(
        Record::new(State::Working)
            .count(1, 4, "services")
            .msg("Rolling out"),
    )
    .unwrap();
    run.status(Record::new(State::Clear)).unwrap();
    run.end(End::new(1, State::Error, "failed")).unwrap();
    let got = String::from_utf8(sink.0.lock().unwrap().clone()).unwrap();
    assert_eq!(got, "\x1b]7501;state=working:progress=25:app=shipit:msg=Um9sbGluZyBvdXQ=\x1b\\\x1b]7501;state=error:app=shipit:msg=ZmFpbGVk\x1b\\");
}

#[test]
fn concurrent_writers_keep_whole_lines() {
    let d = Dir::new("concurrent");
    let dv = dir_var(&d);
    let run = Arc::new(Run::start(options(&[(ENV_DIR, &dv)])).unwrap());
    let threads: Vec<_> = (0..8)
        .map(|i| {
            let run = Arc::clone(&run);
            std::thread::spawn(move || {
                for _ in 0..50 {
                    run.status(
                        Record::new(State::Working)
                            .id(format!("w{i}"))
                            .msg("x".repeat(500)),
                    )
                    .unwrap();
                }
            })
        })
        .collect();
    for t in threads {
        t.join().unwrap();
    }
    run.end(End::new(0, State::Done, "ok")).unwrap();
    let text = fs::read_to_string(d.one()).unwrap();
    assert_eq!(text.lines().count(), 1 + 8 * 50 + 1);
    assert!(text
        .lines()
        .all(|l| serde_json::from_str::<serde_json::Value>(l).is_ok()));
}

#[test]
fn child_env_names_the_run() {
    let d = Dir::new("child");
    let dv = dir_var(&d);
    let run = Run::start(options(&[(ENV_DIR, &dv)])).unwrap();
    assert_eq!(run.child_env(), run.id().map(|id| (ENV_PARENT, id)));
    run.end(End::new(0, State::Done, "ok")).unwrap();
}

#[test]
fn read_file_wants_the_run_id_as_the_file_name() {
    let d = Dir::new("names");
    let line = "{\"type\":\"run\",\"t\":\"2026-12-14T15:02:03.120Z\",\"feed\":\"1.0\",\"run\":\"r1\",\"app\":\"shipit\",\"pid\":1}\n";
    fs::write(d.0.join("r1.jsonl"), line).unwrap();
    fs::write(d.0.join("r2.jsonl"), line).unwrap();
    assert!(read_file(d.0.join("r1.jsonl")).is_ok());
    assert!(matches!(
        read_file(d.0.join("r2.jsonl")),
        Err(ReadError::NotFeed(_))
    ));
}

#[cfg(windows)]
#[test]
fn read_file_refuses_links_and_directories() {
    let d = Dir::new("refuse");
    let target = d.0.join("target");
    fs::write(&target, "{\"type\":\"run\",\"t\":\"2026-12-14T15:02:03.120Z\",\"feed\":\"1.0\",\"run\":\"r1\",\"app\":\"x\",\"pid\":1}\n").unwrap();
    // Creating a symbolic link needs a privilege or developer mode, which
    // CI's Windows runners have.
    std::os::windows::fs::symlink_file(&target, d.0.join("r1.jsonl")).unwrap();
    assert!(matches!(
        read_file(d.0.join("r1.jsonl")),
        Err(ReadError::Refused("a symbolic link"))
    ));
    fs::create_dir(d.0.join("r2.jsonl")).unwrap();
    assert!(matches!(
        read_file(d.0.join("r2.jsonl")),
        Err(ReadError::Refused("not a regular file"))
    ));
}

#[cfg(unix)]
#[test]
fn read_file_refuses_links_and_fifos_without_blocking() {
    let d = Dir::new("refuse");
    let target = d.0.join("target");
    fs::write(&target, "{\"type\":\"run\",\"t\":\"2026-12-14T15:02:03.120Z\",\"feed\":\"1.0\",\"run\":\"r1\",\"app\":\"x\",\"pid\":1}\n").unwrap();
    std::os::unix::fs::symlink(&target, d.0.join("r1.jsonl")).unwrap();
    assert!(matches!(
        read_file(d.0.join("r1.jsonl")),
        Err(ReadError::Refused(_))
    ));
    let fifo = d.0.join("r2.jsonl");
    let c = std::ffi::CString::new(fifo.to_str().unwrap()).unwrap();
    // SAFETY: c is a valid NUL-terminated path.
    assert_eq!(unsafe { libc::mkfifo(c.as_ptr(), 0o600) }, 0);
    let (tx, rx) = std::sync::mpsc::channel();
    std::thread::spawn(move || {
        tx.send(matches!(read_file(&fifo), Err(ReadError::Refused(_))))
            .unwrap()
    });
    assert!(rx
        .recv_timeout(std::time::Duration::from_secs(2))
        .expect("read_file blocked on a FIFO"));
}

#[test]
fn liveness() {
    let line = "{\"type\":\"run\",\"t\":\"2026-12-14T15:02:03.120Z\",\"feed\":\"1.0\",\"run\":\"r1\",\"app\":\"x\",\"pid\":7}\n{\"type\":\"status\",\"t\":\"2026-12-14T15:02:04Z\",\"id\":\"g\",\"state\":\"blocked\",\"kind\":\"permission\"}\n{\"type\":\"action\",\"t\":\"2026-12-14T15:02:05Z\",\"id\":\"g\",\"label\":\"Approve\",\"command\":\"approve\"}\n{\"type\":\"status\",\"t\":\"2026-12-14T15:02:06Z\",\"id\":\"d\",\"state\":\"done\"}\n";
    let feed = read(line.as_bytes()).unwrap();
    let now = at(16, 0);
    let here = |alive: &'static dyn Fn(i64, chrono::DateTime<chrono::FixedOffset>) -> bool| Here {
        alive: Some(alive),
        ..Here::this_host(now)
    };
    let running = feed.condition(&here(&|pid, _| pid == 7));
    assert_eq!(running, Condition::Running);
    assert_eq!(feed.live(running, &Here::at(now)).len(), 2);
    assert_eq!(feed.live_actions(running, &Here::at(now)).len(), 1);
    let lost = feed.condition(&here(&|_, _| false));
    assert_eq!(lost, Condition::Lost);
    assert_eq!(
        feed.live(lost, &Here::at(now))
            .iter()
            .map(|r| r.id.as_deref())
            .collect::<Vec<_>>(),
        vec![Some("d")]
    );
    assert!(feed.live_actions(lost, &Here::at(now)).is_empty());
}

fn at(h: u32, m: u32) -> chrono::DateTime<Utc> {
    Utc.with_ymd_and_hms(2026, 12, 14, h, m, 0).unwrap()
}

/// Options whose clock is set by hand through the returned cell.
/// Options on a clock that moves only when the test moves it, with a flush
/// timer that never fires, so held reports go in only with a call.
fn fixed_clock(vars: &[(&str, &str)]) -> (Options, Arc<Mutex<chrono::DateTime<Utc>>>) {
    let mut o = options(vars);
    let clock = Arc::new(Mutex::new(at(15, 0)));
    let c = Arc::clone(&clock);
    o = o.with_clock(move || *c.lock().unwrap());
    o = o.with_timer(|_, _| Some(Box::new(|| {})));
    (o, clock)
}

#[test]
fn reports_that_keep_their_state_are_throttled_latest_wins() {
    let d = Dir::new("throttle");
    let dv = dir_var(&d);
    let (o, clock) = fixed_clock(&[(ENV_DIR, &dv)]);
    let run = Run::start(o).unwrap();
    for i in 0..10 {
        run.status(
            Record::new(State::Working)
                .id("api")
                .progress(i * 10)
                .msg(format!("file {i}")),
        )
        .unwrap();
    }
    // 90% is held; the next call a second later writes it before its own line.
    *clock.lock().unwrap() += chrono::Duration::from_std(PROGRESS_EVERY).unwrap();
    run.note(Note::new(Level::Info, "a second later")).unwrap();
    run.status(
        Record::new(State::Working)
            .id("api")
            .progress(99)
            .msg("last file"),
    )
    .unwrap(); // held
    run.end(End::new(0, State::Done, "ok")).unwrap(); // writes the held 99% first
    let text = fs::read_to_string(d.one()).unwrap();
    assert_eq!(text.matches("\"id\":\"api\"").count(), 3, "{text}");
    let feed = read_file(d.one()).unwrap();
    assert_eq!(feed.records[0].progress, Some(99));
    assert_eq!(feed.records[0].msg.as_deref(), Some("last file"));
}

#[test]
fn a_state_change_is_never_held() {
    let d = Dir::new("statechange");
    let dv = dir_var(&d);
    let (o, _clock) = fixed_clock(&[(ENV_DIR, &dv)]);
    let run = Run::start(o).unwrap();
    run.status(Record::new(State::Working).id("api").progress(50))
        .unwrap();
    run.status(
        Record::new(State::Blocked)
            .id("api")
            .kind(Kind::Permission)
            .msg("Waits"),
    )
    .unwrap();
    run.action(Action::command("Approve", "approve").id("api"))
        .unwrap();
    let feed = read_file(d.one()).unwrap();
    assert_eq!(feed.records.len(), 1);
    assert_eq!(feed.records[0].state, State::Blocked);
    assert_eq!(feed.actions.len(), 1);
    run.end(End::new(0, State::Done, "ok")).unwrap();
}

#[test]
fn clear_forgets_what_the_throttle_remembers() {
    let d = Dir::new("clearforgets");
    let dv = dir_var(&d);
    let (o, _clock) = fixed_clock(&[(ENV_DIR, &dv)]);
    let run = Run::start(o).unwrap();
    run.status(Record::new(State::Working).id("api/x").msg("step"))
        .unwrap();
    run.status(Record::new(State::Clear).id("api")).unwrap();
    run.status(Record::new(State::Working).id("api/x").msg("step"))
        .unwrap(); // a new record now
    let feed = read_file(d.one()).unwrap();
    assert_eq!(
        feed.records
            .iter()
            .map(|r| r.id.as_deref())
            .collect::<Vec<_>>(),
        vec![Some("api/x")]
    );
    run.end(End::new(0, State::Done, "ok")).unwrap();
}

#[test]
fn a_blocked_end_keeps_its_wait_until_it_expires() {
    let d = Dir::new("blockedend");
    let dv = dir_var(&d);
    let sink = Sink::default();
    let (o, _clock) = fixed_clock(&[(ENV_DIR, &dv)]);
    let run = Run::start(o.terminal(sink.clone())).unwrap();
    let bad = [
        End::new(0, State::Done, "kind without blocked").kind(Kind::Permission),
        End {
            expires: Some("2036-01-01T00:00:00Z".into()),
            ..End::new(0, State::Done, "expires without blocked")
        },
        End {
            expires: Some("tomorrow".into()),
            ..End::new(0, State::Blocked, "bad expires")
        },
    ];
    for e in bad {
        let msg = e.msg.clone();
        assert!(matches!(run.end(e), Err(Error::Invalid(_))), "{msg}");
    }
    run.status(
        Record::new(State::Blocked)
            .id("gate")
            .kind(Kind::Permission)
            .msg("Waits"),
    )
    .unwrap();
    run.action(Action::command("Approve", "shipit approve 1").id("gate"))
        .unwrap();
    run.end(
        End::new(0, State::Blocked, "Waits on approval")
            .kind(Kind::Permission)
            .expires(at(17, 0)),
    )
    .unwrap();
    let term = String::from_utf8(sink.0.lock().unwrap().clone()).unwrap();
    assert!(
        term.contains("state=blocked:kind=permission:app=shipit"),
        "{term:?}"
    );
    let feed = read_file(d.one()).unwrap();
    let end = feed.end.clone().unwrap();
    assert_eq!(end.kind, Some(Kind::Permission));
    let now = at(15, 30);
    assert!(feed.waiting(&Here::at(now)));
    assert_eq!(feed.live_actions(Condition::Ended, &Here::at(now)).len(), 1);
    assert_eq!(feed.live(Condition::Ended, &Here::at(now)).len(), 1);
    assert!(!feed.waiting(&Here::at(at(18, 0))), "past its expires");
    // An expires past WAITING_LIMIT does not keep the wait longer.
    let mut far = feed.clone();
    far.end.as_mut().unwrap().expires = Some("2036-01-01T00:00:00Z".into());
    let ended = chrono::DateTime::parse_from_rfc3339(&end.t)
        .unwrap()
        .with_timezone(&Utc);
    let limit = chrono::Duration::from_std(WAITING_LIMIT).unwrap();
    assert!(far.waiting(&Here::at(ended + limit - chrono::Duration::minutes(1))));
    assert!(!far.waiting(&Here::at(ended + limit + chrono::Duration::minutes(1))));
    far.end.as_mut().unwrap().expires = None;
    assert!(
        !far.waiting(&Here::at(ended + limit + chrono::Duration::minutes(1))),
        "with no expiry a wait lasts WAITING_LIMIT"
    );
}

#[test]
fn a_run_from_another_host_is_unknown() {
    let feed_with = |identity: &str| {
        let line = format!("{{\"type\":\"run\",\"t\":\"2026-12-14T15:02:03.120Z\",\"feed\":\"1.0\",\"run\":\"r1\",\"app\":\"x\",\"pid\":1{identity}}}\n{{\"type\":\"status\",\"t\":\"2026-12-14T15:02:04Z\",\"id\":\"g\",\"state\":\"blocked\",\"kind\":\"permission\"}}\n{{\"type\":\"action\",\"t\":\"2026-12-14T15:02:05Z\",\"id\":\"g\",\"label\":\"Approve\",\"command\":\"approve\"}}\n");
        read(line.as_bytes()).unwrap()
    };
    let now = at(16, 0);
    let looked = std::cell::Cell::new(false);
    let alive = |_: i64, _: chrono::DateTime<chrono::FixedOffset>| {
        looked.set(true);
        true
    };
    let host = |boot, pidns| Here {
        boot,
        pidns,
        alive: Some(&alive),
        now: Some(now),
    };
    for (name, identity, here, want) in [
        (
            "same boot and namespace",
            ",\"boot\":\"b1\",\"pidns\":\"n1\"",
            host("b1", "n1"),
            Condition::Running,
        ),
        (
            "another boot session",
            ",\"boot\":\"b2\"",
            host("b1", "n1"),
            Condition::Unknown,
        ),
        (
            "another pid namespace",
            ",\"pidns\":\"n2\"",
            host("b1", "n1"),
            Condition::Unknown,
        ),
        (
            "a run naming neither",
            "",
            host("b1", "n1"),
            Condition::Running,
        ),
        (
            "a host that cannot read its own",
            ",\"boot\":\"b1\"",
            host("", ""),
            Condition::Unknown,
        ),
    ] {
        looked.set(false);
        let feed = feed_with(identity);
        let got = feed.condition(&here);
        assert_eq!(got, want, "{name}");
        assert_eq!(
            looked.get(),
            want == Condition::Running,
            "{name}: pid looked up"
        );
        if got == Condition::Unknown {
            assert_eq!(feed.live(got, &Here::at(now)).len(), 1, "{name}");
            assert_eq!(feed.live_actions(got, &Here::at(now)).len(), 1, "{name}");
        }
    }
    let later = Here {
        now: Some(now + chrono::Duration::from_std(WAITING_LIMIT).unwrap()),
        ..host("b1", "")
    };
    assert_eq!(
        feed_with(",\"boot\":\"b2\"").condition(&later),
        Condition::Lost
    );
}

#[test]
fn past_the_budget_only_state_and_the_end_go_in() {
    // The budget is reached by writing; a run's own notes past it are refused.
    let d = Dir::new("budget");
    let dv = dir_var(&d);
    let (o, clock) = fixed_clock(&[(ENV_DIR, &dv)]);
    let run = Run::start(o).unwrap();
    // One record reporting a second apart, so the throttle lets each in.
    let filler = "f".repeat(MAX_MSG - 16);
    let mut n = 0;
    while fs::metadata(d.one()).unwrap().len() as usize <= WRITER_BUDGET {
        *clock.lock().unwrap() += chrono::Duration::seconds(1);
        run.status(
            Record::new(State::Working)
                .id("fill")
                .msg(format!("{n} {filler}")),
        )
        .unwrap();
        n += 1;
    }
    let res = run.note(Note::new(Level::Info, "dropped"));
    assert!(
        matches!(&res, Err(Error::Truncated(t)) if t.cause == Cause::Budget && t.skipped()),
        "{res:?}"
    );
    assert!(matches!(
        run.link(Link::new("dropped", "https://example.com")),
        Err(Error::Truncated(_))
    ));
    run.status(Record::new(State::Working).id("a").msg("kept"))
        .unwrap();
    *clock.lock().unwrap() += chrono::Duration::seconds(5);
    run.status(
        Record::new(State::Working)
            .id("a")
            .msg("a changed message past the budget is dropped"),
    )
    .unwrap();
    run.action(Action::command("kept", "approve").id("a"))
        .unwrap();
    run.end(End::new(0, State::Done, "the end always fits"))
        .unwrap();
    let feed = read_file(d.one()).unwrap();
    assert!(
        !feed.truncated,
        "the writer kept the file within what a reader reads"
    );
    let a = feed
        .records
        .iter()
        .find(|r| r.id.as_deref() == Some("a"))
        .unwrap();
    assert_eq!(a.msg.as_deref(), Some("kept"));
    assert_eq!(feed.actions.len(), 1);
    assert!(feed.end.is_some());
}

#[test]
fn reader_caps_what_it_keeps() {
    let head = "{\"type\":\"run\",\"t\":\"2026-12-14T15:02:03.120Z\",\"feed\":\"1.0\",\"run\":\"r1\",\"app\":\"x\",\"pid\":1}\n";
    let mut b = String::from(head);
    for i in 0..MAX_RECORDS + 1 {
        b += &format!("{{\"type\":\"status\",\"t\":\"2026-12-14T15:02:04Z\",\"id\":\"r{i}\",\"state\":\"working\"}}\n");
    }
    for i in 0..MAX_LINKS + 1 {
        b += &format!("{{\"type\":\"link\",\"t\":\"2026-12-14T15:02:04Z\",\"label\":\"l{i}\",\"url\":\"https://example.com/{i}\"}}\n");
    }
    for i in 0..MAX_ACTIONS + 1 {
        b += &format!("{{\"type\":\"action\",\"t\":\"2026-12-14T15:02:04Z\",\"id\":\"a{i}\",\"label\":\"x\",\"command\":\"c{i}\"}}\n");
    }
    b += "{\"type\":\"action\",\"t\":\"2026-12-14T15:02:05Z\",\"id\":\"a0\",\"label\":\"x\",\"command\":\"replaced\"}\n";
    for i in 0..MAX_NOTES + 1 {
        b += &format!("{{\"type\":\"note\",\"t\":\"2026-12-14T15:02:04Z\",\"level\":\"info\",\"msg\":\"n{i}\"}}\n");
    }
    for _ in 0..MAX_IGNORED + 1 {
        b += "x\n";
    }
    let feed = read(b.as_bytes()).unwrap();
    assert!(feed.truncated);
    assert_eq!(
        (
            feed.records.len(),
            feed.links.len(),
            feed.actions.len(),
            feed.notes.len(),
            feed.ignored.len()
        ),
        (MAX_RECORDS, MAX_LINKS, MAX_ACTIONS, MAX_NOTES, MAX_IGNORED)
    );
    assert_eq!(feed.actions[0].command.as_deref(), Some("replaced"));
    let pad = format!("{}\n", "x".repeat(MAX_LINE - 1)).repeat(MAX_FILE_BYTES / MAX_LINE + 1);
    let tail = "{\"type\":\"end\",\"t\":\"2026-12-14T15:02:06Z\",\"exit\":0,\"state\":\"done\",\"msg\":\"past the cap\"}\n";
    let feed = read(format!("{head}{pad}{tail}").as_bytes()).unwrap();
    assert!(
        feed.truncated && feed.end.is_none(),
        "an end past MAX_FILE_BYTES is not read"
    );
}

#[test]
fn a_writer_keeps_to_what_a_reader_keeps() {
    let d = Dir::new("counts");
    let dv = dir_var(&d);
    let run = Run::start(options(&[(ENV_DIR, &dv)])).unwrap();
    let mut skipped = 0;
    let mut count = |r: Result<(), Error>| {
        if matches!(&r, Err(Error::Truncated(t)) if matches!(t.cause, Cause::Limit { max, what } if max == what.max()) && t.to_string().contains("a run keeps at most"))
        {
            skipped += 1;
        }
    };
    for i in 0..MAX_RECORDS + 5 {
        count(run.status(Record::new(State::Working).id(format!("r{i}"))));
    }
    for i in 0..MAX_LINKS + 5 {
        count(run.link(Link::new(format!("l{i}"), "https://example.com")));
    }
    for i in 0..MAX_ACTIONS + 5 {
        count(run.action(Action::command("x", i.to_string()).id(format!("a{i}"))));
    }
    for _ in 0..MAX_NOTES + 5 {
        count(run.note(Note::new(Level::Info, "n")));
    }
    run.end(End::new(0, State::Done, "ok")).unwrap();
    assert_eq!(skipped, 4 * 5);
    let feed = read_file(d.one()).unwrap();
    assert!(
        !feed.truncated,
        "a conforming feed is never cut short by a reader"
    );
    assert_eq!(
        (
            feed.records.len(),
            feed.links.len(),
            feed.actions.len(),
            feed.notes.len()
        ),
        (MAX_RECORDS, MAX_LINKS, MAX_ACTIONS, MAX_NOTES)
    );
    assert!(feed.end.is_some());
}

#[test]
fn at_the_counts_known_items_still_update_and_a_clear_frees_room() {
    let d = Dir::new("countclear");
    let dv = dir_var(&d);
    let run = Run::start(options(&[(ENV_DIR, &dv)])).unwrap();
    for i in 0..MAX_RECORDS {
        run.status(Record::new(State::Working).id(format!("s/{i}")))
            .unwrap();
    }
    for i in 0..MAX_LINKS {
        run.link(Link::new(format!("l{i}"), "https://example.com"))
            .unwrap();
    }
    for i in 0..MAX_ACTIONS {
        run.action(Action::command("x", "c").id(format!("a{i}")))
            .unwrap();
    }
    run.status(Record::new(State::Done).id("s/0"))
        .expect("a known record at the cap");
    run.link(Link::new("l0", "https://example.com/new"))
        .expect("a known link at the cap");
    run.action(Action::command("x", "replaced").id("a0"))
        .expect("a known action at the cap");
    assert!(
        run.status(Record::new(State::Working).id("t")).is_err(),
        "a new record at the cap is skipped"
    );
    run.status(Record::new(State::Clear).id("s")).unwrap();
    run.status(Record::new(State::Working).id("t"))
        .expect("a clear frees room");
    run.end(End::new(0, State::Done, "ok")).unwrap();
}

/// Stands in for the flush timer: it records each arming and stop, and fires
/// only when the test says so.
#[derive(Default)]
struct FakeTimer {
    delays: Vec<std::time::Duration>,
    fires: Vec<Option<Task>>,
    stops: usize,
}

fn fake_timer(o: Options) -> (Options, Arc<Mutex<FakeTimer>>) {
    let timer: Arc<Mutex<FakeTimer>> = Arc::default();
    let t = Arc::clone(&timer);
    let o = o.with_timer(move |d, f| {
        let mut fake = t.lock().unwrap();
        fake.delays.push(d);
        fake.fires.push(Some(f));
        let t = Arc::clone(&t);
        Some(Box::new(move || t.lock().unwrap().stops += 1))
    });
    (o, timer)
}

#[test]
fn a_held_report_is_written_without_another_call() {
    let d = Dir::new("heldflush");
    let dv = dir_var(&d);
    let (o, clock) = fixed_clock(&[(ENV_DIR, &dv)]);
    let (o, timer) = fake_timer(o);
    let run = Run::start(o).unwrap();
    let advance = |ms: i64| *clock.lock().unwrap() += chrono::Duration::milliseconds(ms);
    let fire = |i: usize| {
        let f = timer.lock().unwrap().fires[i].take().expect("fired once");
        f();
    };
    let arms = || timer.lock().unwrap().fires.len();
    let lines = || fs::read_to_string(d.one()).unwrap().matches('\n').count();
    let report = |id: &str, msg: &str| {
        run.status(Record::new(State::Working).id(id).msg(msg))
            .unwrap()
    };

    report("a", "a1"); // a due again at +1s
    advance(500);
    report("b", "b1"); // b due again at +1.5s
    advance(300);
    report("a", "a2"); // held
    advance(100);
    report("b", "b2"); // held, same timer
    {
        let t = timer.lock().unwrap();
        assert_eq!(t.fires.len(), 1, "two held reports arm one timer");
        assert!(
            !t.delays[0].is_zero() && t.delays[0] <= PROGRESS_EVERY,
            "{:?}",
            t.delays
        );
    }

    // Fired before the run's clock says anything is due: it rearms, positive.
    fire(0);
    assert_eq!(arms(), 2, "an early fire rearms");
    assert!(!timer.lock().unwrap().delays[1].is_zero());
    // At +1.1s a is due and b is not: a is written, and the timer rearms
    // for b.
    advance(200);
    let before = lines();
    fire(1);
    assert_eq!(lines(), before + 1, "the due report is written");
    assert_eq!(arms(), 3, "the timer rearms for the rest");
    // b is due: written, and with nothing held the timer does not arm again.
    advance(1000);
    fire(2);
    assert_eq!(arms(), 3, "with nothing held the timer does not arm again");
    let feed = read_file(d.one()).unwrap();
    let msgs: Vec<_> = feed.records.iter().map(|r| r.msg.as_deref()).collect();
    assert_eq!(
        msgs,
        [Some("a2"), Some("b2")],
        "the held reports reached the file on their own"
    );

    // Held again, then the end: end stops the timer, and a late fire does
    // nothing.
    advance(100);
    report("b", "b3"); // within a second of b2
    run.end(End::new(0, State::Done, "ok")).unwrap();
    assert_eq!(
        timer.lock().unwrap().stops,
        1,
        "end stops the running timer"
    );
    let after = lines();
    fire(arms() - 1);
    assert_eq!(
        lines(),
        after,
        "a timer that fires after the end writes nothing"
    );
}

#[test]
fn a_dropped_run_writes_what_it_held() {
    let d = Dir::new("helddrop");
    let dv = dir_var(&d);
    let (o, _clock) = fixed_clock(&[(ENV_DIR, &dv)]);
    let run = Run::start(o).unwrap();
    run.status(Record::new(State::Working).id("api").msg("Dispatching"))
        .unwrap();
    run.status(Record::new(State::Working).id("api").msg("Waiting"))
        .unwrap();
    drop(run);
    let feed = read_file(d.one()).unwrap();
    assert_eq!(feed.records[0].msg.as_deref(), Some("Waiting"));
}

#[test]
fn future_dated_lines_cannot_keep_a_run_live() {
    let now = at(16, 0);
    let elsewhere = Here {
        boot: "b1",
        pidns: "",
        alive: None,
        now: Some(now),
    };
    let feed = |lines: &[&str]| {
        let text = format!(
            "{{\"type\":\"run\",\"t\":\"2026-12-14T15:00:00.000Z\",\"feed\":\"1.0\",\"run\":\"r1\",\"app\":\"x\",\"pid\":1,\"boot\":\"b2\"}}\n{}\n",
            lines.join("\n")
        );
        read(text.as_bytes()).unwrap()
    };
    let status_at = |t: chrono::DateTime<Utc>| {
        format!(
            "{{\"type\":\"status\",\"t\":{:?},\"state\":\"working\"}}",
            t.to_rfc3339_opts(chrono::SecondsFormat::Millis, true)
        )
    };
    // An ignored line, however dated, neither keeps the run nor ends it.
    let kept = "{\"type\":\"status\",\"t\":\"2026-12-14T15:59:00Z\",\"state\":\"working\"}";
    let ignored = "{\"type\":\"status\",\"t\":\"2100-01-01T00:00:00Z\",\"state\":\"bogus\"}";
    assert_eq!(
        feed(&[kept, ignored]).condition(&elsewhere),
        Condition::Unknown
    );
    let slack = now + chrono::Duration::hours(1);
    assert_eq!(
        feed(&[&status_at(slack)]).condition(&elsewhere),
        Condition::Unknown,
        "a line exactly an hour ahead"
    );
    assert_eq!(
        feed(&[&status_at(slack + chrono::Duration::seconds(1))]).condition(&elsewhere),
        Condition::Lost,
        "a line past an hour ahead"
    );
    let end = feed(&[
        "{\"type\":\"status\",\"t\":\"2026-12-14T15:00:01Z\",\"id\":\"g\",\"state\":\"blocked\",\"kind\":\"permission\"}",
        "{\"type\":\"action\",\"t\":\"2026-12-14T15:00:02Z\",\"id\":\"g\",\"label\":\"Approve\",\"command\":\"approve\"}",
        "{\"type\":\"end\",\"t\":\"2099-01-01T00:00:00Z\",\"exit\":0,\"state\":\"blocked\",\"kind\":\"permission\",\"msg\":\"waits\"}",
    ]);
    assert!(
        !end.waiting(&Here::at(now)),
        "an end dated far ahead keeps no wait live"
    );
    assert!(end
        .live_actions(Condition::Ended, &Here::at(now))
        .is_empty());
}

#[test]
fn a_here_with_no_check_uses_the_crate_alive() {
    if !cfg!(any(target_os = "macos", target_os = "linux", windows)) {
        return; // no start-time reader here
    }
    let now = Utc::now();
    let here = Here::this_host(now);
    assert!(here.alive.is_none());
    let run = |pid: u32, t: chrono::DateTime<Utc>| {
        let line = format!(
            "{{\"type\":\"run\",\"t\":{:?},\"feed\":\"1.0\",\"run\":\"r1\",\"app\":\"x\",\"pid\":{pid},\"boot\":{:?},\"pidns\":{:?}}}\n",
            t.to_rfc3339_opts(chrono::SecondsFormat::Millis, true),
            here.boot,
            here.pidns
        );
        read(line.as_bytes()).unwrap()
    };
    let me = std::process::id();
    assert_eq!(
        run(me, now).condition(&here),
        Condition::Running,
        "this process"
    );
    let mut child = std::process::Command::new(std::env::current_exe().unwrap())
        .arg("--list")
        .stdout(std::process::Stdio::null())
        .spawn()
        .unwrap();
    let pid = child.id();
    child.wait().unwrap();
    assert_eq!(
        run(pid, now).condition(&here),
        Condition::Lost,
        "an ended process"
    );
    assert_eq!(
        run(me, now + chrono::Duration::hours(2)).condition(&here),
        Condition::Lost,
        "a run line dated ahead of now, even for a live pid"
    );
    let unset = Here { now: None, ..here };
    assert_eq!(
        run(me, now).condition(&unset),
        Condition::Running,
        "a Here with no now reads at the current time"
    );
}

#[cfg(unix)]
#[test]
fn a_feed_that_cannot_be_created_reads_as_an_io_error() {
    use std::os::unix::fs::PermissionsExt;
    let d = Dir::new("ioerr");
    fs::set_permissions(&d.0, fs::Permissions::from_mode(0o500)).unwrap();
    let run = Run::start(options(&[(ENV_DIR, &dir_var(&d))])).unwrap();
    fs::set_permissions(&d.0, fs::Permissions::from_mode(0o700)).unwrap();
    assert!(!run.enabled());
    let Some(Error::Io(e)) = run.err() else {
        panic!("{:?}", run.err())
    };
    assert_eq!(e.kind(), std::io::ErrorKind::PermissionDenied);
    run.end(End::new(0, State::Done, "ok"))
        .expect("a failed feed does not fail the program");
}

#[test]
fn truncation_messages_match_the_go_package() {
    let msg = |kind, cause| TruncatedError { kind, cause }.to_string();
    assert_eq!(
        msg(
            LineKind::Link,
            Cause::Limit {
                what: Countable::Links,
                max: 256
            }
        ),
        "statusfeed: a run keeps at most 256 links; link line skipped"
    );
    assert_eq!(
        msg(LineKind::Note, Cause::Budget),
        format!("statusfeed: the feed is past its {WRITER_BUDGET}-byte budget; note line skipped")
    );
    assert_eq!(
        msg(LineKind::Status, Cause::TooLong),
        "statusfeed: status line over 8192 bytes; skipped"
    );
    assert_eq!(
        msg(
            LineKind::End,
            Cause::Shortened {
                dropped: vec!["a".into(), "b".into()]
            }
        ),
        "statusfeed: end line over 8192 bytes; dropped outcome keys a, b"
    );
    assert_eq!(
        msg(LineKind::Note, Cause::Shortened { dropped: vec![] }),
        "statusfeed: note line over 8192 bytes; shortened it"
    );
}

#[test]
fn a_timer_that_cannot_start_is_tried_again() {
    let d = Dir::new("timerretry");
    let dv = dir_var(&d);
    let (o, clock) = fixed_clock(&[(ENV_DIR, &dv)]);
    let calls = Arc::new(Mutex::new(0));
    let armed: Arc<Mutex<Vec<Task>>> = Arc::default();
    let (c, a) = (Arc::clone(&calls), Arc::clone(&armed));
    let o = o.with_timer(move |_, task| {
        let mut n = c.lock().unwrap();
        *n += 1;
        if *n == 1 {
            return None; // as when no thread can start
        }
        a.lock().unwrap().push(task);
        Some(Box::new(|| {}))
    });
    let run = Run::start(o).unwrap();
    let advance = |ms| *clock.lock().unwrap() += chrono::Duration::milliseconds(ms);
    let report = |msg: &str| {
        run.status(Record::new(State::Working).id("api").msg(msg))
            .unwrap()
    };
    report("one");
    advance(200);
    report("two"); // held; the timer cannot start
    assert_eq!(*calls.lock().unwrap(), 1);
    advance(200);
    report("three"); // held again; the timer is tried again
    assert_eq!(*calls.lock().unwrap(), 2, "a failed timer is not left set");
    advance(600);
    let fire = armed.lock().unwrap().pop().expect("the second try started");
    fire();
    let feed = read_file(d.one()).unwrap();
    assert_eq!(feed.records[0].msg.as_deref(), Some("three"));
    run.end(End::new(0, State::Done, "ok")).unwrap();
}

#[test]
fn invalid_input_names_the_rule_it_broke() {
    let run = Run::start(options(&[])).unwrap();
    let rule = |r: Result<(), Error>| match r {
        Err(Error::Invalid(e)) => (e.rule(), Error::Invalid(e).to_string()),
        other => panic!("{other:?}"),
    };
    assert_eq!(
        rule(run.status(Record::new(State::Done).progress(5))),
        (
            Rule::Progress,
            "statusfeed: progress goes with working or blocked, not done".into()
        )
    );
    assert_eq!(
        rule(run.link(Link::new("Run", "ftp://example.com"))).0,
        Rule::Url
    );
    assert_eq!(
        rule(run.status(Record::new(State::Working).id("a//b"))).0,
        Rule::Id
    );
    assert_eq!(
        rule(run.end(End::new(0, State::Done, "ok").expires(Utc::now()))).0,
        Rule::Expires
    );
    let Err(Error::Invalid(e)) = Run::start(Options::new("bad app")) else {
        panic!("an app name with a space is refused")
    };
    assert_eq!(e.rule(), Rule::App);
    let mut report = osc7501::Report::new(osc7501::State::Working);
    report.progress = Some(140);
    let e = osc7501::encode(&report).unwrap_err();
    assert_eq!(
        (e.rule(), e.to_string()),
        (
            Rule::Progress,
            "osc7501: progress 140 is outside 0 to 100".into()
        )
    );
    let _: &dyn std::error::Error = &e;
}

#[test]
fn a_read_failure_keeps_its_io_error() {
    let d = Dir::new("readerr");
    let e = read_file(d.0.join("missing.jsonl")).unwrap_err();
    assert!(matches!(e, ReadError::Io(_)), "{e:?}");
    assert!(
        e.to_string().starts_with("reading the feed failed: "),
        "{e}"
    );
    let source = std::error::Error::source(&e).expect("the I/O error is its source");
    let io = source.downcast_ref::<std::io::Error>().unwrap();
    assert_eq!(io.kind(), std::io::ErrorKind::NotFound);
}

#[test]
fn percent_holds_counts_near_the_i64_limit() {
    assert_eq!(percent(i64::MAX - 1, i64::MAX), Some(99));
    assert_eq!(percent(i64::MAX, i64::MAX), Some(100));
    assert_eq!(percent(i64::MAX / 2, i64::MAX), Some(49));
    assert_eq!(percent(1, 0), None);
    let sink = Sink::default();
    let run = Run::start(options(&[]).terminal(sink.clone())).unwrap();
    run.status(Record::new(State::Working).count(i64::MAX / 4, i64::MAX, "bytes"))
        .unwrap();
    let got = String::from_utf8(sink.0.lock().unwrap().clone()).unwrap();
    assert!(got.contains(":progress=24:"), "{got}");
}
