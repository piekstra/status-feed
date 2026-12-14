package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	statusfeed "github.com/piekstra/status-feed"
)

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
	if code := run([]string{"show"}, &out, &errOut); code != 0 {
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
	run([]string{"show", dir}, &out, &out)
	want := "p1 | release | ended\n  End: done, exit 0: released\n    c1 | check | ended\n      End: done, exit 0: clean\n"
	if out.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestValidateListsIgnoredLines(t *testing.T) {
	var out bytes.Buffer
	code := run([]string{"validate", "../../testdata/conformance/invalid-lines.jsonl", "../../testdata/conformance/basic.jsonl"}, &out, &out)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 21 || !strings.HasSuffix(lines[20], "the last line has no line feed") {
		t.Errorf("got %d lines:\n%s", len(lines), out.String())
	}
	out.Reset()
	if code := run([]string{"validate", "../../testdata/conformance/basic.jsonl"}, &out, &out); code != 0 || out.Len() != 0 {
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
		run([]string{"show", dir}, &out, &out)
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
	run([]string{"show", dir}, &out, &errOut)
	run([]string{"validate", filepath.Join(dir, "r1.jsonl")}, &out, &out)
	if strings.ContainsRune(out.String()+errOut.String(), 0x1b) {
		t.Errorf("a raw escape reached the output:\n%q\n%q", out.String(), errOut.String())
	}
}
