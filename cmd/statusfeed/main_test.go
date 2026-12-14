package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	statusfeed "github.com/piekstra/status-feed"
)

// testNow is the time the CLI tests run at: after the fixtures were written
// and well before any wait they name expires.
var testNow = time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)

func TestShowARunningRunWithABlockedRecord(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(statusfeed.EnvDir, dir)
	r, err := statusfeed.Start(statusfeed.Options{App: "shipit", Title: "release api"})
	if err != nil {
		t.Fatal(err)
	}
	r.Status(statusfeed.Record{State: statusfeed.Working, Msg: "Rolling out"})
	r.Status(statusfeed.Record{ID: "api/gate", State: statusfeed.Blocked, Kind: statusfeed.Permission, Title: "Gate", Msg: "Waits on approval"})
	r.Action(statusfeed.Action{ID: "api/gate", Label: "Approve", Command: "shipit approve 11f72f"})
	// The run stays open while show reads it; end it so its file can be removed.
	t.Cleanup(func() { r.End(statusfeed.End{State: statusfeed.Done, Msg: "ok"}) })

	var out, errOut bytes.Buffer
	// The run was written just now, so it is judged now, not at testNow.
	if code := run([]string{"show"}, &out, &errOut, statusfeed.Alive, time.Now()); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	want := r.ID() + " | shipit | running | release api\n" +
		"  (root) | working | Rolling out\n" +
		"  api/gate | blocked (permission) | Gate: Waits on approval\n" +
		"  Action: Approve: shipit approve 11f72f\n"
	if out.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestShowNestsAChildRunUnderItsParent(t *testing.T) {
	dir := t.TempDir()
	parent := `{"type":"run","t":"2026-12-14T15:00:00.000Z","feed":"1.0","run":"p1","app":"release","pid":1}` + "\n" +
		`{"type":"end","t":"2026-12-14T15:09:00.000Z","exit":0,"state":"done","msg":"released"}` + "\n"
	child := `{"type":"run","t":"2026-12-14T15:01:00.000Z","feed":"1.0","run":"c1","app":"check","pid":1,"parent":"p1"}` + "\n" +
		`{"type":"end","t":"2026-12-14T15:02:00.000Z","exit":0,"state":"done","msg":"clean"}` + "\n"
	os.WriteFile(filepath.Join(dir, "p1.jsonl"), []byte(parent), 0o600)
	os.WriteFile(filepath.Join(dir, "c1.jsonl"), []byte(child), 0o600)
	var out bytes.Buffer
	run([]string{"show", dir}, &out, &out, statusfeed.Alive, testNow)
	want := "p1 | release | ended\n  End: done, exit 0: released\n    c1 | check | ended\n      End: done, exit 0: clean\n"
	if out.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestValidateListsIgnoredLines(t *testing.T) {
	var out bytes.Buffer
	code := run([]string{"validate", "../../testdata/conformance/invalid-lines.jsonl", "../../testdata/conformance/basic.jsonl"}, &out, &out, statusfeed.Alive, testNow)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 21 || !strings.HasSuffix(lines[20], "the last line has no line feed") {
		t.Errorf("got %d lines:\n%s", len(lines), out.String())
	}
	out.Reset()
	if code := run([]string{"validate", "../../testdata/conformance/basic.jsonl"}, &out, &out, statusfeed.Alive, testNow); code != 0 || out.Len() != 0 {
		t.Errorf("a valid feed: exit %d, output %q", code, out.String())
	}
}

func TestShowSurvivesParentLoops(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []struct{ run, parent string }{{"a", "b"}, {"b", "a"}, {"c", "c"}} {
		line := `{"type":"run","t":"2026-12-14T15:00:00.000Z","feed":"1.0","run":"` + f.run + `","app":"x","pid":1,"parent":"` + f.parent + `"}` + "\n" +
			`{"type":"end","t":"2026-12-14T15:01:00.000Z","exit":0,"state":"done","msg":"ok"}` + "\n"
		os.WriteFile(filepath.Join(dir, f.run+".jsonl"), []byte(line), 0o600)
	}
	done := make(chan string, 1)
	go func() {
		var out bytes.Buffer
		run([]string{"show", dir}, &out, &out, statusfeed.Alive, testNow)
		done <- out.String()
	}()
	select {
	case out := <-done:
		for _, id := range []string{"a |", "b |", "c |"} {
			if strings.Count(out, id) != 1 {
				t.Errorf("want %q once:\n%s", id, out)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("show did not finish")
	}
}

func TestReasonsQuotingAFeedAreEscaped(t *testing.T) {
	dir := t.TempDir()
	line := `{"type":"run","t":"2026-12-14T15:00:00.000Z","feed":"1.0","run":"r1","app":"x","pid":1,"origin":{"A\u001b]0;owned\u0007":5}}` + "\n"
	os.WriteFile(filepath.Join(dir, "r1.jsonl"), []byte(line), 0o600)
	var out, errOut bytes.Buffer
	run([]string{"show", dir}, &out, &errOut, statusfeed.Alive, testNow)
	run([]string{"validate", filepath.Join(dir, "r1.jsonl")}, &out, &out, statusfeed.Alive, testNow)
	if strings.ContainsRune(out.String()+errOut.String(), 0x1b) {
		t.Errorf("a raw escape reached the output:\n%q\n%q", out.String(), errOut.String())
	}
}

const ended = `{"type":"run","t":"2026-12-14T15:00:00.000Z","feed":"1.0","run":"e1","app":"x","pid":1}` + "\n" +
	`{"type":"end","t":"2026-12-14T15:01:00.000Z","exit":0,"state":"done","msg":"ok"}` + "\n"

func TestShowReadsARunWithNoEndAndAGoneProcessAsLost(t *testing.T) {
	dir := t.TempDir()
	line := `{"type":"run","t":"2026-12-14T15:00:00.000Z","feed":"1.0","run":"l1","app":"x","pid":4242}` + "\n" +
		`{"type":"status","t":"2026-12-14T15:00:01.000Z","id":"g","state":"blocked","kind":"permission","msg":"Waits"}` + "\n" +
		`{"type":"action","t":"2026-12-14T15:00:02.000Z","id":"g","label":"Approve","command":"approve 1"}` + "\n" +
		`{"type":"status","t":"2026-12-14T15:00:03.000Z","id":"d","state":"done","msg":"Built"}` + "\n"
	os.WriteFile(filepath.Join(dir, "l1.jsonl"), []byte(line), 0o600)
	gone := func(int, time.Time) bool { return false }
	var out bytes.Buffer
	if code := run([]string{"show", dir}, &out, &out, gone, testNow); code != 0 {
		t.Fatalf("exit %d", code)
	}
	want := "l1 | x | lost\n  d | done | Built\n  End: none; process 4242 is gone, so the run stopped without reporting\n"
	if out.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestShowJSONHasASchemaAndRuns(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "e1.jsonl"), []byte(ended), 0o600)
	var out, errOut bytes.Buffer
	if code := run([]string{"show", "--json", dir}, &out, &errOut, statusfeed.Alive, testNow); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var got struct {
		Schema string `json:"schema"`
		Runs   []struct {
			File      string `json:"file"`
			Condition string `json:"condition"`
			Run       struct {
				Run string `json:"run"`
			} `json:"run"`
			End *struct {
				Msg string `json:"msg"`
			} `json:"end"`
		} `json:"runs"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	if got.Schema != "statusfeed-show/1" || len(got.Runs) != 1 || got.Runs[0].Condition != "ended" ||
		got.Runs[0].File != filepath.Join(dir, "e1.jsonl") || got.Runs[0].Run.Run != "e1" || got.Runs[0].End.Msg != "ok" {
		t.Errorf("got %+v", got)
	}
	out.Reset()
	run([]string{"show", "--json", t.TempDir()}, &out, &errOut, statusfeed.Alive, testNow)
	if strings.TrimSpace(out.String()) != "{\n  \"schema\": \"statusfeed-show/1\",\n  \"runs\": []\n}" {
		t.Errorf("an empty directory: %q", out.String())
	}
}

func TestShowExitCodes(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "bad.jsonl"), []byte("not a feed\n"), 0o600)
	var out bytes.Buffer
	if code := run([]string{"show", filepath.Join(dir, "bad.jsonl")}, &out, &out, statusfeed.Alive, testNow); code != 1 {
		t.Errorf("a bad file named on its own: exit %d, want 1", code)
	}
	if code := run([]string{"show", filepath.Join(dir, "missing.jsonl")}, &out, &out, statusfeed.Alive, testNow); code != 1 {
		t.Errorf("a missing file: exit %d, want 1", code)
	}
	if code := run([]string{"show", dir}, &out, &out, statusfeed.Alive, testNow); code != 0 {
		t.Errorf("a directory holding a bad file: exit %d, want 0", code)
	}
	if code := run([]string{"show", dir, "--json"}, &out, &out, statusfeed.Alive, testNow); code != 2 {
		t.Errorf("a flag after the path: exit %d, want 2", code)
	}
	if code := run([]string{"validate", "--strict", "x.jsonl"}, &out, &out, statusfeed.Alive, testNow); code != 2 {
		t.Errorf("validate with a flag: exit %d, want 2", code)
	}
}

// endedBlocked is a run that exited while its gate waits on approval, with
// its wait expiring an hour after testNow.
const endedBlocked = `{"type":"run","t":"2026-12-14T15:02:03.120Z","feed":"1.0","run":"w1","app":"shipit","title":"watch a release","pid":4242}
{"type":"status","t":"2026-12-14T15:02:05.000Z","id":"api/gate","state":"blocked","kind":"permission","title":"Gate","msg":"Waits on environment protection"}
{"type":"action","t":"2026-12-14T15:02:05.010Z","id":"api/gate","label":"Approve the production apply","command":"shipit approve 11f72f"}
{"type":"status","t":"2026-12-14T15:02:06.000Z","id":"api/infra","state":"working","title":"Infra"}
{"type":"end","t":"2026-12-14T15:02:07.000Z","exit":0,"state":"blocked","kind":"permission","expires":"2026-12-14T17:00:00Z","msg":"Waits on environment protection"}
`

func TestShowKeepsTheApprovalOfARunThatEndedBlocked(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "w1.jsonl"), []byte(endedBlocked), 0o600)
	var out bytes.Buffer
	run([]string{"show", dir}, &out, &out, func(int, time.Time) bool { return false }, testNow)
	for _, want := range []string{"| ended |", "api/gate | blocked (permission) | Gate: Waits on environment protection", "Action: Approve the production apply: shipit approve 11f72f", "End: blocked, exit 0"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "api/infra") {
		t.Errorf("a working record is not live once the run ended:\n%s", out.String())
	}
	out.Reset()
	run([]string{"show", dir}, &out, &out, func(int, time.Time) bool { return false }, testNow.Add(2*time.Hour))
	if strings.Contains(out.String(), "Action:") || strings.Contains(out.String(), "api/gate") {
		t.Errorf("an expired wait is not shown:\n%s", out.String())
	}
	out.Reset()
	run([]string{"show", "--json", dir}, &out, &out, func(int, time.Time) bool { return false }, testNow)
	var got struct {
		Runs []struct {
			Waiting     bool              `json:"waiting"`
			LiveActions []json.RawMessage `json:"live_actions"`
		} `json:"runs"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || len(got.Runs) != 1 || !got.Runs[0].Waiting || len(got.Runs[0].LiveActions) != 1 {
		t.Errorf("show --json: %v %s", err, out.String())
	}
}

func TestShowMarksARunFromAnotherHostUnknown(t *testing.T) {
	dir := t.TempDir()
	feed := `{"type":"run","t":"2026-12-14T15:30:00.000Z","feed":"1.0","run":"c1","app":"x","pid":7,"boot":"0123456789abcdef"}` + "\n" +
		`{"type":"status","t":"2026-12-14T15:30:01.000Z","state":"working","msg":"Building in a container"}` + "\n"
	os.WriteFile(filepath.Join(dir, "c1.jsonl"), []byte(feed), 0o600)
	var out bytes.Buffer
	run([]string{"show", dir}, &out, &out, func(int, time.Time) bool { t.Error("not looked up"); return true }, testNow)
	if !strings.Contains(out.String(), "c1 | x | unknown (not verifiable here)") || !strings.Contains(out.String(), "(root) | working | Building in a container") {
		t.Errorf("got:\n%s", out.String())
	}
}

func TestShowAndValidateSayWhenAFileIsTruncated(t *testing.T) {
	dir := t.TempDir()
	head := `{"type":"run","t":"2026-12-14T15:00:00.000Z","feed":"1.0","run":"big","app":"x","pid":1}` + "\n"
	pad := strings.Repeat(strings.Repeat("x", statusfeed.MaxLine-1)+"\n", statusfeed.MaxFileBytes/statusfeed.MaxLine+1)
	path := filepath.Join(dir, "big.jsonl")
	os.WriteFile(path, []byte(head+pad), 0o600)
	var out bytes.Buffer
	run([]string{"show", dir}, &out, &out, func(int, time.Time) bool { return false }, testNow)
	if !strings.Contains(out.String(), "larger than a reader keeps") {
		t.Errorf("show:\n%s", out.String())
	}
	out.Reset()
	if code := run([]string{"validate", path}, &out, &out, nil, testNow); code != 1 || !strings.Contains(out.String(), "larger than a reader keeps") {
		t.Errorf("validate exit %d:\n%.300s", code, out.String())
	}
}
