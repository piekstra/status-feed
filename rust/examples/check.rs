//! Reads every feed in a directory and fails on any line it would ignore,
//! for checking this crate against feeds another writer made:
//! `cargo run --example check -- <dir>`.

use std::process::ExitCode;

fn main() -> ExitCode {
    let Some(dir) = std::env::args().nth(1) else {
        eprintln!("usage: check <directory>");
        return ExitCode::from(2);
    };
    let mut bad = false;
    let mut seen = 0;
    for entry in std::fs::read_dir(&dir).expect("a readable directory") {
        let path = entry.expect("a directory entry").path();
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
                println!("{}: {e}", path.display());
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
