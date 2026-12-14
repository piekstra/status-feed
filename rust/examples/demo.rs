//! Writes a short feed, for checking the Rust writer against other readers:
//! `STATUS_FEED_DIR=$dir cargo run --example demo`, then
//! `statusfeed validate $dir/*.jsonl`.

use status_feed::{Action, End, Kind, Level, Link, Note, Options, Record, Run, State};

fn main() {
    let run = Run::start(
        Options::new("rust-demo")
            .version(env!("CARGO_PKG_VERSION"))
            .title("release api 2.4.1 to production"),
    )
    .expect("a valid app name");
    let _ = run.status(Record::new(State::Working).msg("Releasing api"));
    let _ = run.status(
        Record::new(State::Blocked)
            .id("api/gate")
            .kind(Kind::Permission)
            .title("Gate")
            .msg("Waits on environment protection"),
    );
    let _ = run.action(
        Action::command("Approve the production apply", "shipit approve 11f72f").id("api/gate"),
    );
    let _ = run.link(
        Link::new("Deploy workflow run", "https://example.com/runs/9123")
            .id("api")
            .rel("run"),
    );
    let _ = run.status(
        Record::new(State::Working)
            .id("api/infra")
            .count(3, 5, "tasks")
            .title("Infra"),
    );
    let _ = run.note(
        Note::new(Level::Warn, "Production carries little traffic before 9am")
            .id("api")
            .detail("Silence is not failure.\n\tTrigger traffic to confirm.")
            .at("deploy.yaml", 12),
    );
    let _ = run.status(
        Record::new(State::Done)
            .id("api/gate")
            .title("Gate")
            .msg("Approved"),
    );
    let _ = run.end(
        End::new(0, State::Done, "api serves 2.4.1 in production")
            .outcome("verdict", "serving")
            .outcome("tasks", 5),
    );
    println!(
        "{}",
        run.err().map_or_else(
            || "ok".into(),
            |e| match std::error::Error::source(&e) {
                Some(cause) => format!("{e}: {cause}"),
                None => e.to_string(),
            },
        )
    );
}
