//! Runs the writer and the host-side reader end to end on this machine and
//! prints what each step showed: the OSC 7501 terminal mirror, the
//! once-a-second hold written by the timer, and `condition`, `waiting`,
//! `live` and `live_actions` on a live and an ended feed. It fails when a
//! step shows something else: `cargo run --example walkthrough`.

use std::io::Write;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use chrono::Utc;
use status_feed::*;

/// A terminal that keeps what it was sent.
#[derive(Clone, Default)]
struct Terminal(Arc<Mutex<Vec<u8>>>);

impl Write for Terminal {
    fn write(&mut self, b: &[u8]) -> std::io::Result<usize> {
        self.0.lock().unwrap().extend_from_slice(b);
        Ok(b.len())
    }
    fn flush(&mut self) -> std::io::Result<()> {
        Ok(())
    }
}

impl Terminal {
    /// What was sent since the last call, with ESC and BEL spelled out.
    fn take(&self) -> String {
        let bytes = std::mem::take(&mut *self.0.lock().unwrap());
        String::from_utf8_lossy(&bytes)
            .replace('\x1b', "\\e")
            .replace('\x07', "\\a")
    }
}

fn main() {
    let dir = std::env::temp_dir().join(format!("status-feed-walkthrough-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).unwrap();
    let dir = std::fs::canonicalize(dir).unwrap();
    let dir_var = dir.to_string_lossy().into_owned();
    let term = Terminal::default();
    let mut o = Options::new("walkthrough")
        .title("show the crate end to end")
        .terminal(term.clone());
    o = o.with_env(move |k| (k == ENV_DIR).then(|| dir_var.clone()));
    let run = Run::start(o).unwrap();
    let path = dir.join(format!("{}.jsonl", run.id().unwrap()));
    let here = || Here::this_host(Utc::now());
    println!("feed: {}", path.display());
    println!("this host: boot {:?} pidns {:?}", here().boot, here().pidns);

    run.status(Record::new(State::Working).msg("Deploying api"))
        .unwrap();
    let sent = term.take();
    println!("terminal after the root report: {sent}");
    // The message travels base64-encoded.
    assert!(sent.starts_with("\\e]7501;state=working:app=walkthrough:msg="));

    run.status(Record::new(State::Working).id("api").msg("Dispatching"))
        .unwrap();
    run.status(
        Record::new(State::Working)
            .id("api")
            .msg("Waiting for the workflow"),
    )
    .unwrap();
    let api = |p: &std::path::Path| {
        std::fs::read_to_string(p)
            .unwrap()
            .lines()
            .filter(|l| l.contains("\"id\":\"api\""))
            .map(|l| l.to_string())
            .collect::<Vec<_>>()
    };
    let at_once = api(&path);
    println!("api lines right after two reports: {}", at_once.len());
    for l in &at_once {
        println!("  {l}");
    }
    assert_eq!(at_once.len(), 1, "the second report is held");
    std::thread::sleep(Duration::from_millis(1300));
    let later = api(&path);
    println!("api lines 1.3s later, with no other call: {}", later.len());
    for l in &later {
        println!("  {l}");
    }
    assert_eq!(later.len(), 2, "the timer wrote the held report");
    assert!(later[1].contains("Waiting for the workflow"));

    run.status(
        Record::new(State::Blocked)
            .id("gate")
            .kind(Kind::Permission)
            .msg("Waiting for approval"),
    )
    .unwrap();
    run.action(Action::command("Approve", "shipit approve 42").id("gate"))
        .unwrap();
    let feed = read_file(&path).unwrap();
    let h = here();
    let c = feed.condition(&h);
    let ids = |rs: Vec<&Record>| {
        rs.iter()
            .map(|r| r.id.clone().unwrap_or_else(|| "(root)".into()))
            .collect::<Vec<_>>()
    };
    println!(
        "live feed: condition {c:?}, waiting {}, live {:?}, live_actions {}",
        feed.waiting(&h),
        ids(feed.live(c, &h)),
        feed.live_actions(c, &h).len()
    );
    assert_eq!(c, Condition::Running, "this process wrote it and runs");
    assert_eq!(feed.live(c, &h).len(), 3);
    assert_eq!(feed.live_actions(c, &h).len(), 1);

    run.end(
        End::new(0, State::Blocked, "waits on approval")
            .kind(Kind::Permission)
            .expires(Utc::now() + chrono::Duration::hours(1)),
    )
    .unwrap();
    let sent = term.take();
    println!("terminal after the end: {sent}");
    assert!(sent.starts_with("\\e]7501;state=blocked:kind=permission:app=walkthrough:"));
    let feed = read_file(&path).unwrap();
    let h = here();
    let c = feed.condition(&h);
    println!(
        "ended feed: condition {c:?}, waiting {}, live {:?}, live_actions {}",
        feed.waiting(&h),
        ids(feed.live(c, &h)),
        feed.live_actions(c, &h).len()
    );
    assert_eq!(c, Condition::Ended);
    assert!(feed.waiting(&h), "a blocked end waits until it expires");
    assert_eq!(ids(feed.live(c, &h)), ["gate"]);
    assert_eq!(feed.live_actions(c, &h).len(), 1);
    let past = Here::at(Utc::now() + chrono::Duration::hours(2));
    println!(
        "ended feed two hours on: waiting {}, live {:?}, live_actions {}",
        feed.waiting(&past),
        ids(feed.live(c, &past)),
        feed.live_actions(c, &past).len()
    );
    assert!(!feed.waiting(&past) && feed.live_actions(c, &past).is_empty());
    println!(
        "last error: {}",
        run.err().map_or_else(
            || "none".into(),
            |e| match std::error::Error::source(&e) {
                Some(cause) => format!("{e}: {cause}"),
                None => e.to_string(),
            },
        )
    );
    std::fs::remove_dir_all(&dir).unwrap();
}
