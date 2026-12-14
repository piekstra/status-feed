//! Reads every feed in a directory and fails on any line it would ignore,
//! or on a feed whose host identity is not this host's, for checking this
//! crate against feeds another writer made on this host:
//! `cargo run --example check -- <dir>`. It exits 0 when every feed passes,
//! 1 for a failure its output describes, and 2 for a usage error, as the
//! `statusfeed` command does.

use std::process::ExitCode;

use chrono::Utc;
use status_feed::{Condition, Here};

fn main() -> ExitCode {
    let Some(dir) = std::env::args().nth(1) else {
        eprintln!("usage: check <directory>");
        return ExitCode::from(2);
    };
    let here = Here::this_host(Utc::now());
    let mut bad = false;
    let mut seen = 0;
    let entries = match std::fs::read_dir(&dir) {
        Ok(entries) => entries,
        Err(e) => {
            eprintln!("check: {dir}: {e}");
            return ExitCode::FAILURE;
        }
    };
    for entry in entries {
        let path = match entry {
            Ok(entry) => entry.path(),
            Err(e) => {
                eprintln!("check: {dir}: {e}");
                return ExitCode::FAILURE;
            }
        };
        if path.extension().and_then(|e| e.to_str()) != Some("jsonl") {
            continue;
        }
        seen += 1;
        match status_feed::read_file(&path) {
            Ok(feed) => {
                for p in &feed.ignored {
                    println!("{}:{}: {}", path.display(), p.line, p.reason);
                    bad = true;
                }
                // An ended run reads as ended wherever it was written, so
                // judge the host as if the run had not ended: one written
                // here must not read as written elsewhere.
                let mut open = feed.clone();
                open.end = None;
                if open.condition(&here) == Condition::Unknown {
                    println!(
                        "{}: boot {:?} pidns {:?} is not this host's",
                        path.display(),
                        feed.run.boot,
                        feed.run.pidns
                    );
                    bad = true;
                }
                if feed.partial || feed.truncated {
                    println!(
                        "{}: partial {} truncated {}",
                        path.display(),
                        feed.partial,
                        feed.truncated
                    );
                    bad = true;
                }
                println!(
                    "{}: {} records, {} links, {} actions, {} notes, end {:?}",
                    feed.run.run,
                    feed.records.len(),
                    feed.links.len(),
                    feed.actions.len(),
                    feed.notes.len(),
                    feed.end.as_ref().map(|e| e.state)
                );
            }
            Err(e) => {
                match std::error::Error::source(&e) {
                    Some(cause) => println!("{}: {e}: {cause}", path.display()),
                    None => println!("{}: {e}", path.display()),
                }
                bad = true;
            }
        }
    }
    if seen == 0 {
        println!("no feeds in {dir}");
        bad = true;
    }
    if bad {
        ExitCode::FAILURE
    } else {
        ExitCode::SUCCESS
    }
}
