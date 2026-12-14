//! The shared fixtures in ../testdata/conformance: this crate derives the
//! same state from each feed as the Go package does.

use std::fs;
use std::path::Path;

use serde_json::{json, Value};

fn contract(path: &Path) -> Value {
    let file = fs::File::open(path).unwrap();
    match status_feed::read(file) {
        Err(status_feed::ReadError::NotFeed(_)) => json!({"not_feed": true}),
        Err(e) => panic!("{}: {e}", path.display()),
        Ok(feed) => {
            let mut v = json!({
                "run": feed.run,
                "records": feed.records,
                "links": feed.links,
                "actions": feed.actions,
                "notes": feed.notes,
                "end": feed.end,
                "ignored": feed.ignored.iter().map(|p| json!({"line": p.line})).collect::<Vec<_>>(),
            });
            if feed.partial {
                v["partial"] = json!(true);
            }
            v
        }
    }
}

#[test]
fn every_fixture_reads_as_expected() {
    let dir = Path::new(env!("CARGO_MANIFEST_DIR")).join("../testdata/conformance");
    let mut seen = 0;
    let mut failures = Vec::new();
    for entry in fs::read_dir(&dir).unwrap() {
        let path = entry.unwrap().path();
        if path.extension().and_then(|e| e.to_str()) != Some("jsonl") {
            continue;
        }
        seen += 1;
        let expected_path = path.with_extension("expected.json");
        let expected: Value = serde_json::from_slice(&fs::read(&expected_path).unwrap()).unwrap();
        let got = contract(&path);
        if got != expected {
            failures.push(format!(
                "{}:\n{}",
                path.display(),
                serde_json::to_string_pretty(&got).unwrap()
            ));
        }
    }
    assert!(seen >= 10, "found {seen} fixtures");
    assert!(failures.is_empty(), "{}", failures.join("\n\n"));
}
