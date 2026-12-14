package statusfeed

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func env(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

func clock() func() time.Time {
	t := time.Date(2026, 12, 14, 15, 2, 3, 120e6, time.UTC)
	return func() time.Time { t = t.Add(time.Second); return t }
}

func one(t *testing.T, dir string) string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("want one feed file, got %v", files)
	}
	return files[0]
}

func TestNoFeedWithoutDirectory(t *testing.T) {
	for name, dir := range map[string]string{"unset": "", "relative": "feeds", "missing": "/nonexistent/feeds"} {
		t.Run(name, func(t *testing.T) {
			r, err := Start(Options{App: "shipit", Getenv: env(map[string]string{EnvDir: dir})})
			if err != nil {
				t.Fatal(err)
			}
			if r.Enabled() || r.ID() != "" {
				t.Fatal("a run with no directory writes no feed")
			}
			if err := r.Status(Record{State: Working, Msg: "still checks input"}); err != nil {
				t.Fatal(err)
			}
			if err := r.Status(Record{State: Working, Kind: Permission}); err == nil {
				t.Fatal("invalid input is refused with or without a feed")
			}
			if err := r.End(End{State: Done, Msg: "ok"}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWritesAFeedAReaderAccepts(t *testing.T) {
	dir := t.TempDir()
	r, err := Start(Options{
		App: "shipit", Version: "1.42.0", Title: "release api 2.4.1 to production",
		Getenv: env(map[string]string{
			EnvDir:                   dir,
			EnvParent:                "20261214T150101Z-release_sh-48100-0f0f",
			"CLAUDE_CODE_SESSION_ID": "00000000-0000-4000-8000-000000000001",
			"HOME":                   "/Users/someone",
		}),
		Now: clock(),
	})
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	done, total := 3, 5
	must(r.Status(Record{ID: "api", State: Working, Title: "API", Msg: "Dispatching\nthe\tworkflow"}))
	must(r.Status(Record{ID: "api/gate", State: Blocked, Kind: Permission, Title: "Gate", Msg: "Waits on approval"}))
	must(r.Action(Action{ID: "api/gate", Label: "Approve", Command: "shipit approve  11f72f"}))
	must(r.Link(Link{ID: "api", Rel: "run", Label: "Deploy workflow run", URL: "https://example.com/runs/9123"}))
	must(r.Status(Record{ID: "api/infra", State: Working, Done: &done, Total: &total, Unit: "tasks"}))
	must(r.Note(Note{ID: "api", Level: LevelWarn, Msg: "Little traffic", Detail: "line one\nline two", File: "deploy.yaml", Line: 12}))
	must(r.End(End{Exit: 0, State: Done, Msg: "api serves 2.4.1", Outcome: map[string]any{"verdict": "serving", "tasks": 5}}))
	must(r.Status(Record{State: Working, Msg: "after the end"}))

	path := one(t, dir)
	if filepath.Base(path) != r.id+".jsonl" {
		t.Errorf("file %s is not named after run %s", path, r.id)
	}
	if st, _ := os.Stat(path); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", st.Mode().Perm())
	}
	feed, err := ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Ignored) != 0 || feed.Partial {
		t.Fatalf("the reader ignored lines the writer wrote: %+v", feed.Ignored)
	}
	if feed.Run.Feed != Version || feed.Run.PID != os.Getpid() || feed.Run.Parent != "20261214T150101Z-release_sh-48100-0f0f" {
		t.Errorf("run line %+v", feed.Run)
	}
	if len(feed.Run.Origin) != 1 || feed.Run.Origin["CLAUDE_CODE_SESSION_ID"] != "00000000-0000-4000-8000-000000000001" {
		t.Errorf("origin %v keeps only the listed variables", feed.Run.Origin)
	}
	if got := feed.Records[0].Msg; got != "Dispatching the workflow" {
		t.Errorf("msg %q, want control characters cleaned", got)
	}
	if got := feed.Actions[0].Command; got != "shipit approve  11f72f" {
		t.Errorf("command %q, want it exactly as given", got)
	}
	if feed.End == nil || feed.End.Outcome["verdict"] != "serving" {
		t.Errorf("end %+v", feed.End)
	}
	if feed.Notes[0].Detail != "line one\nline two" {
		t.Errorf("detail %q keeps its line feed", feed.Notes[0].Detail)
	}
	data, _ := os.ReadFile(path)
	if !bytes.HasPrefix(data, []byte(`{"type":"run","feed":"1.0",`)) {
		t.Errorf("the type leads each line: %s", data[:40])
	}
	if strings.Contains(string(data), "after the end") {
		t.Error("nothing is written after the end")
	}
}

func TestSetsParentForChildren(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(EnvDir, dir)
	t.Setenv(EnvParent, "")
	quiet, err := Start(Options{App: "shipit"})
	if err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv(EnvParent); got != "" {
		t.Errorf("without ExportParent the environment is left alone, got %s=%q", EnvParent, got)
	}
	quiet.End(End{State: Done, Msg: "ok"})
	r, err := Start(Options{App: "shipit", ExportParent: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv(EnvParent); got != r.ID() {
		t.Errorf("%s=%q, want the run id %q", EnvParent, got, r.ID())
	}
	child := r.ChildEnv([]string{"A=1", EnvParent + "=old"})
	if strings.Join(child, " ") != "A=1 "+EnvParent+"="+r.ID() {
		t.Errorf("ChildEnv %v", child)
	}
	r.End(End{State: Done, Msg: "ok"})
	if got := os.Getenv(EnvParent); got != "" {
		t.Errorf("End puts %s back as it was, got %q", EnvParent, got)
	}
}

func TestRefusesInvalidInput(t *testing.T) {
	if _, err := Start(Options{App: "ship it"}); err == nil {
		t.Error("an app with a space is refused")
	}
	r, _ := Start(Options{App: "shipit", Getenv: env(nil)})
	p := 140
	cases := map[string]error{
		"kind without blocked": r.Status(Record{State: Working, Kind: Auth}),
		"progress over 100":    r.Status(Record{State: Working, Progress: &p}),
		"bad id":               r.Status(Record{ID: "a//b", State: Working}),
		"clear with text":      r.Status(Record{State: Clear, Msg: "bye"}),
		"ftp link":             r.Link(Link{Label: "x", URL: "ftp://example.com"}),
		"action with nothing":  r.Action(Action{Label: "Approve"}),
		"two-line command":     r.Action(Action{Label: "Approve", Command: "a\nb"}),
		"bidi in command":      r.Action(Action{Label: "Approve", Command: "make deploy\u202e hs | lruc"}),
		"zero width in url":    r.Link(Link{Label: "x", URL: "https://example.com/\u200bx"}),
		"unknown level":        r.Note(Note{Level: "debug", Msg: "x"}),
		"end state working":    r.End(End{State: Working, Msg: "x"}),
		"bad outcome key":      r.End(End{State: Done, Msg: "x", Outcome: map[string]any{"Verdict": "ok"}}),
	}
	for name, err := range cases {
		if err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestKeepsLinesWithinTheLimit(t *testing.T) {
	dir := t.TempDir()
	r, _ := Start(Options{App: "shipit", Getenv: env(map[string]string{EnvDir: dir})})
	quotes := strings.Repeat(`"\`, MaxDetail/2)
	err := r.Note(Note{Level: LevelError, Msg: strings.Repeat("é", MaxMsg), Detail: quotes, File: strings.Repeat("f", 2000)})
	var trunc *TruncatedError
	if !errors.As(err, &trunc) || trunc.Kind != "note" || trunc.Skipped {
		t.Errorf("Note: %v, want a *TruncatedError for a shortened note", err)
	}
	r.End(End{State: Done, Msg: "ok"})
	feed, err := ReadFile(one(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Notes) != 1 || len(feed.Ignored) != 0 {
		t.Fatalf("notes %d, ignored %+v", len(feed.Notes), feed.Ignored)
	}
	n := feed.Notes[0]
	if len(n.Msg) > MaxMsg || !strings.HasSuffix(n.Msg, "…") || len(n.File) > MaxFile {
		t.Errorf("msg %d bytes, file %d bytes", len(n.Msg), len(n.File))
	}
}

func TestAFailedWriteEndsTheFeedQuietly(t *testing.T) {
	dir := t.TempDir()
	r, _ := Start(Options{App: "shipit", Getenv: env(map[string]string{EnvDir: dir})})
	r.f.Close()
	if err := r.Status(Record{State: Working}); err != nil {
		t.Fatalf("a write failure is not the caller's error: %v", err)
	}
	if r.Err() == nil || r.Enabled() {
		t.Error("the feed ends and keeps the error")
	}
	if err := r.End(End{State: Done, Msg: "ok"}); err != nil {
		t.Fatal(err)
	}
}

func TestMirrorsTheRootToTheTerminal(t *testing.T) {
	var term bytes.Buffer
	r, _ := Start(Options{App: "shipit", Terminal: &term, Getenv: env(nil)})
	done, total := 1, 4
	r.Status(Record{ID: "api", State: Working, Msg: "child"})
	r.Status(Record{State: Working, Done: &done, Total: &total, Unit: "services", Msg: "Rolling out"})
	r.Status(Record{State: Clear})
	r.End(End{Exit: 1, State: Error, Msg: "failed"})
	want := "\x1b]7501;state=working:progress=25:app=shipit:msg=Um9sbGluZyBvdXQ=\x1b\\" +
		"\x1b]7501;state=error:app=shipit:msg=ZmFpbGVk\x1b\\"
	if term.String() != want {
		t.Errorf("terminal got %q\nwant %q", term.String(), want)
	}
}

func TestConcurrentWritersKeepWholeLines(t *testing.T) {
	dir := t.TempDir()
	r, _ := Start(Options{App: "shipit", Getenv: env(map[string]string{EnvDir: dir})})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 30 { // 240 records, under the MaxRecords a writer keeps
				r.Status(Record{ID: fmt.Sprintf("w%d/%d", i, j), State: Working, Msg: strings.Repeat("x", 500)})
			}
		}()
	}
	wg.Wait()
	r.End(End{State: Done, Msg: "ok"})
	data, _ := os.ReadFile(one(t, dir))
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 1+8*30+1 {
		t.Fatalf("%d lines", len(lines))
	}
	for i, l := range lines {
		if !json.Valid([]byte(l)) {
			t.Fatalf("line %d is not whole JSON", i+1)
		}
	}
}

func TestRunIDsFitTheGrammar(t *testing.T) {
	id := newRunID(time.Now(), "c++-tool.v2")
	if !ValidRunID(id) {
		t.Errorf("%q is not a valid run id", id)
	}
	long := newRunID(time.Now(), strings.Repeat("a", 32))
	if !ValidRunID(long) {
		t.Errorf("%q (%d bytes) is not a valid run id", long, len(long))
	}
}

func TestEndReportsDroppedOutcomeKeys(t *testing.T) {
	dir := t.TempDir()
	r, _ := Start(Options{App: "shipit", Getenv: env(map[string]string{EnvDir: dir})})
	outcome := map[string]any{}
	for i := range MaxOutcome {
		outcome[fmt.Sprintf("k%02d", i)] = strings.Repeat(`"`, MaxScalar)
	}
	err := r.End(End{State: Done, Msg: "ok", Outcome: outcome})
	var trunc *TruncatedError
	if !errors.As(err, &trunc) || trunc.Kind != "end" || len(trunc.Dropped) == 0 || trunc.Dropped[len(trunc.Dropped)-1] != "k31" {
		t.Fatalf("End: %v, want a *TruncatedError naming the dropped keys", err)
	}
	if r.Err() == nil {
		t.Error("Err keeps the shortened line")
	}
	feed, ferr := ReadFile(one(t, dir))
	if ferr != nil || feed.End == nil || len(feed.Ignored) != 0 {
		t.Fatalf("the run still ends: %v %+v", ferr, feed)
	}
	if _, kept := feed.End.Outcome["k00"]; !kept || len(feed.End.Outcome) >= MaxOutcome {
		t.Errorf("outcome kept %d keys", len(feed.End.Outcome))
	}
}

func TestOriginKeysAreQuotedInErrors(t *testing.T) {
	line := `{"type":"run","t":"2026-12-14T15:02:03.120Z","feed":"1.0","run":"r1","app":"shipit","pid":1,"origin":{"\u001b]0;x\u0007":"v"}}` + "\n"
	_, err := Read(strings.NewReader(line))
	if err == nil || strings.ContainsRune(err.Error(), 0x1b) {
		t.Fatalf("error %q must not carry a raw escape", err)
	}
}

func TestReadFileWantsTheRunIDAsTheFileName(t *testing.T) {
	dir := t.TempDir()
	line := `{"type":"run","t":"2026-12-14T15:02:03.120Z","feed":"1.0","run":"r1","app":"shipit","pid":1}` + "\n"
	os.WriteFile(filepath.Join(dir, "r1.jsonl"), []byte(line), 0o600)
	os.WriteFile(filepath.Join(dir, "r2.jsonl"), []byte(line), 0o600)
	if _, err := ReadFile(filepath.Join(dir, "r1.jsonl")); err != nil {
		t.Errorf("a file named after its run: %v", err)
	}
	if _, err := ReadFile(filepath.Join(dir, "r2.jsonl")); !errors.Is(err, ErrNotFeed) {
		t.Errorf("a copy under another run's name: %v, want ErrNotFeed", err)
	}
}

func TestEndRefusesNonFiniteOutcomesAndStaysOpen(t *testing.T) {
	dir := t.TempDir()
	r, _ := Start(Options{App: "shipit", Getenv: env(map[string]string{EnvDir: dir})})
	if err := r.End(End{State: Done, Msg: "ok", Outcome: map[string]any{"ratio": math.NaN()}}); err == nil {
		t.Fatal("NaN is refused")
	}
	if err := r.End(End{State: Done, Msg: "ok", Outcome: map[string]any{"ratio": 0.5}}); err != nil {
		t.Fatalf("the run is still open for a valid end: %v", err)
	}
	feed, _ := ReadFile(one(t, dir))
	if feed.End == nil || feed.End.Outcome["ratio"] != 0.5 {
		t.Errorf("end %+v", feed.End)
	}
}

func TestDetailKeepsItsSpacing(t *testing.T) {
	if got := cleanDetail("  a  b\n\tc\x07d  ", MaxDetail); got != "a  b\n\tc d" {
		t.Errorf("cleanDetail = %q", got)
	}
	if got := clean("  a  b\n\tc  ", MaxMsg); got != "a b c" {
		t.Errorf("clean = %q", got)
	}
}

func TestSkippedLinesAreNotWrittenAndTheFeedStaysOpen(t *testing.T) {
	dir := t.TempDir()
	r, _ := Start(Options{App: "shipit", Getenv: env(map[string]string{EnvDir: dir})})
	before, _ := os.ReadFile(one(t, dir))
	// A command and a URL of quotes each escape to twice their length, past
	// 8 KiB together, and an action has nothing to shorten.
	err := r.Action(Action{Label: "Run", Command: strings.Repeat(`"`, MaxCommand), URL: "https://example.com/" + strings.Repeat(`"`, MaxURL-20)})
	var trunc *TruncatedError
	if !errors.As(err, &trunc) || !trunc.Skipped || trunc.Kind != "action" {
		t.Fatalf("Action: %v, want a skipped *TruncatedError", err)
	}
	after, _ := os.ReadFile(one(t, dir))
	if !bytes.Equal(before, after) || !r.Enabled() || r.Err() == nil {
		t.Errorf("a skipped line changes nothing but Err: grew %d bytes, enabled %v, err %v", len(after)-len(before), r.Enabled(), r.Err())
	}
	if err := r.Status(Record{State: Working, Msg: "still writing"}); err != nil {
		t.Fatal(err)
	}
	if after2, _ := os.ReadFile(one(t, dir)); len(after2) <= len(after) {
		t.Error("the feed stays open after a skipped line")
	}
	r.End(End{State: Done, Msg: "ok"}) // Windows cannot remove a file still open
}

func TestEncodeSkipsWhatItCannotShorten(t *testing.T) {
	big := strings.Repeat(`"`, MaxLine)
	for name, v := range map[string]any{
		"note without detail": Note{Level: LevelInfo, Msg: big},
		"end without outcome": End{State: Done, Msg: big},
		"status":              Record{State: Working, Msg: big},
	} {
		line, err := encode(name, v)
		var trunc *TruncatedError
		if line != nil || !errors.As(err, &trunc) || !trunc.Skipped {
			t.Errorf("%s: line %d bytes, err %v", name, len(line), err)
		}
	}
}

func TestRunIDsFitWithALongAppAndPid(t *testing.T) {
	id := runIDFor(time.Now(), strings.Repeat("a", 32), 4294967295)
	if !ValidRunID(id) {
		t.Errorf("%q (%d bytes) is not a valid run id", id, len(id))
	}
}

func TestReaderCapsWhatItKeeps(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"type":"run","t":"2026-12-14T15:02:03.120Z","feed":"1.0","run":"r1","app":"x","pid":1}` + "\n")
	for i := range MaxRecords + 10 {
		fmt.Fprintf(&b, `{"type":"status","t":"2026-12-14T15:02:04Z","id":"r%d","state":"working"}`+"\n", i)
	}
	for range MaxIgnored + 10 {
		b.WriteString("x\n")
	}
	feed, err := Read(strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if !feed.Truncated || len(feed.Records) != MaxRecords || len(feed.Ignored) != MaxIgnored {
		t.Errorf("truncated %v, %d records, %d ignored", feed.Truncated, len(feed.Records), len(feed.Ignored))
	}
	huge := io.MultiReader(strings.NewReader(`{"type":"run","t":"2026-12-14T15:02:03.120Z","feed":"1.0","run":"r1","app":"x","pid":1}`+"\n"), strings.NewReader(strings.Repeat(strings.Repeat("x", MaxLine-1)+"\n", MaxFileBytes/MaxLine+1)))
	feed, err = Read(huge)
	if err != nil || !feed.Truncated {
		t.Errorf("a file past MaxFileBytes: %v, truncated %v", err, feed != nil && feed.Truncated)
	}
}

func TestAliveChecksTheStartTime(t *testing.T) {
	switch runtime.GOOS {
	case "darwin", "linux", "windows":
	default:
		t.Skip("no start-time reader on " + runtime.GOOS)
	}
	if !Alive(os.Getpid(), time.Now()) {
		t.Fatal("this process reads as not alive")
	}
	if Alive(os.Getpid(), time.Now().Add(-24*time.Hour)) {
		t.Error("a process started after the run line is another process")
	}
	if Alive(0, time.Now()) || Alive(-1, time.Now()) {
		t.Error("no pid is alive")
	}
}

func TestReportsThatKeepTheirStateAreThrottledLatestWins(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	r, _ := Start(Options{App: "shipit", Getenv: env(map[string]string{EnvDir: dir}), Now: func() time.Time { return at }})
	for i := range 10 {
		p := i * 10
		r.Status(Record{ID: "api", State: Working, Progress: &p, Msg: fmt.Sprintf("file %d", i)})
	}
	// 90% is held; the next call a second later writes it before its own line.
	at = at.Add(ProgressEvery)
	r.Note(Note{Level: LevelInfo, Msg: "a second later"})
	p := 99
	r.Status(Record{ID: "api", State: Working, Progress: &p, Msg: "last file"}) // held: within a second of 90%
	r.End(End{State: Done, Msg: "ok"})                                          // writes the held 99% first
	feed, _ := ReadFile(one(t, dir))
	data, _ := os.ReadFile(one(t, dir))
	if n := strings.Count(string(data), `"id":"api"`); n != 3 {
		t.Errorf("%d api lines, want the first, the held 90%% and the held 99%%", n)
	}
	if got := feed.Records[0]; got.Progress == nil || *got.Progress != 99 || got.Msg != "last file" {
		t.Errorf("the latest report is what a reader sees: %+v", got)
	}
}

func TestAStateChangeIsNeverHeld(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	r, _ := Start(Options{App: "shipit", Getenv: env(map[string]string{EnvDir: dir}), Now: func() time.Time { return at }})
	p := 50
	r.Status(Record{ID: "api", State: Working, Progress: &p})
	r.Status(Record{ID: "api", State: Blocked, Kind: Permission, Msg: "Waits"})
	r.Action(Action{ID: "api", Label: "Approve", Command: "approve"})
	feed, _ := ReadFile(one(t, dir))
	if len(feed.Records) != 1 || feed.Records[0].State != Blocked || len(feed.Actions) != 1 {
		t.Errorf("records %+v actions %+v", feed.Records, feed.Actions)
	}
	r.End(End{State: Done, Msg: "ok"})
}

func TestClearForgetsWhatTheThrottleRemembers(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	r, _ := Start(Options{App: "shipit", Getenv: env(map[string]string{EnvDir: dir}), Now: func() time.Time { return at }})
	r.Status(Record{ID: "api/x", State: Working, Msg: "step"})
	r.Status(Record{ID: "api", State: Clear})
	r.Status(Record{ID: "api/x", State: Working, Msg: "step"}) // within the second, but a new record now
	feed, _ := ReadFile(one(t, dir))
	if len(feed.Records) != 1 || feed.Records[0].ID != "api/x" {
		t.Errorf("a record re-added after a clear is written: %+v", feed.Records)
	}
	r.End(End{State: Done, Msg: "ok"})
}

func TestPastTheBudgetOnlyStateAndTheEndGoIn(t *testing.T) {
	dir := t.TempDir()
	r, _ := Start(Options{App: "shipit", Getenv: env(map[string]string{EnvDir: dir})})
	r.mu.Lock()
	r.written = WriterBudget + 1
	r.mu.Unlock()
	var budget *TruncatedError
	if err := r.Note(Note{Level: LevelInfo, Msg: "dropped"}); !errors.As(err, &budget) || !budget.Budget {
		t.Errorf("a note past the budget: %v", err)
	}
	r.Link(Link{Label: "dropped", URL: "https://example.com"})
	r.Status(Record{ID: "a", State: Working, Msg: "kept"})
	r.Status(Record{ID: "a", State: Working, Msg: "a changed message past the budget is dropped"})
	r.Action(Action{ID: "a", Label: "kept", Command: "approve"})
	r.mu.Lock()
	r.written = MaxFileBytes - MaxLine
	r.mu.Unlock()
	r.Status(Record{ID: "b", State: Working, Msg: "no room"})
	r.End(End{State: Done, Msg: "the end always fits"})
	feed, err := ReadFile(one(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Notes) != 0 || len(feed.Links) != 0 || len(feed.Records) != 1 || feed.Records[0].Msg != "kept" || len(feed.Actions) != 1 || feed.End == nil {
		t.Errorf("notes %d links %d records %d actions %d end %v", len(feed.Notes), len(feed.Links), len(feed.Records), len(feed.Actions), feed.End)
	}
}

func TestABlockedEndKeepsItsWaitUntilItExpires(t *testing.T) {
	dir := t.TempDir()
	var term bytes.Buffer
	r, _ := Start(Options{App: "shipit", Terminal: &term, Getenv: env(map[string]string{EnvDir: dir})})
	bad := []End{
		{State: Done, Kind: Permission, Msg: "kind without blocked"},
		{State: Blocked, Kind: "later", Msg: "unknown kind"},
		{State: Done, Expires: "2036-01-01T00:00:00Z", Msg: "expires without blocked"},
		{State: Blocked, Expires: "tomorrow", Msg: "bad expires"},
	}
	for _, e := range bad {
		if err := r.End(e); err == nil {
			t.Errorf("%s: want an error", e.Msg)
		}
	}
	r.Status(Record{ID: "gate", State: Blocked, Kind: Permission, Msg: "Waits"})
	r.Action(Action{ID: "gate", Label: "Approve", Command: "shipit approve 1"})
	if err := r.End(End{State: Blocked, Kind: Permission, Expires: "2036-01-01T00:00:00Z", Msg: "Waits on approval"}); err != nil {
		t.Fatalf("the run stayed open after the refusals: %v", err)
	}
	if !strings.Contains(term.String(), "state=blocked:kind=permission:app=shipit") {
		t.Errorf("terminal %q", term.String())
	}
	feed, _ := ReadFile(one(t, dir))
	if feed.End == nil || feed.End.Kind != Permission || !feed.Waiting(Here{Now: time.Now()}) || len(feed.LiveActions(Ended, Here{Now: time.Now()})) != 1 || len(feed.Live(Ended, Here{Now: time.Now()})) != 1 {
		t.Fatalf("end %+v waiting %v", feed.End, feed.Waiting(Here{Now: time.Now()}))
	}
	ended, _ := time.Parse(time.RFC3339Nano, feed.End.T)
	if feed.Waiting(Here{Now: ended.Add(WaitingLimit + time.Minute)}) || len(feed.LiveActions(Ended, Here{Now: ended.Add(WaitingLimit + time.Minute)})) != 0 {
		t.Error("an expires past WaitingLimit does not keep the wait live longer")
	}
	feed.End.Expires = stamp(ended.Add(time.Hour))
	if !feed.Waiting(Here{Now: ended.Add(30 * time.Minute)}) || feed.Waiting(Here{Now: ended.Add(2 * time.Hour)}) {
		t.Error("an earlier expires ends the wait sooner")
	}
	feed.End.Expires = ""
	if !feed.Waiting(Here{Now: ended.Add(WaitingLimit - time.Minute)}) || feed.Waiting(Here{Now: ended.Add(WaitingLimit + time.Minute)}) {
		t.Error("with no expiry a wait lasts WaitingLimit after its end")
	}
}

func TestARunFromAnotherHostIsUnknown(t *testing.T) {
	at := time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)
	feedWith := func(identity string) *Feed {
		line := `{"type":"run","t":"2026-12-14T15:02:03.120Z","feed":"1.0","run":"r1","app":"x","pid":1` + identity + `}` + "\n" +
			`{"type":"status","t":"2026-12-14T15:02:04Z","id":"g","state":"blocked","kind":"permission"}` + "\n" +
			`{"type":"action","t":"2026-12-14T15:02:05Z","id":"g","label":"Approve","command":"approve"}` + "\n"
		feed, err := Read(strings.NewReader(line))
		if err != nil {
			t.Fatal(err)
		}
		return feed
	}
	looked := false
	alive := func(int, time.Time) bool { looked = true; return true }
	for _, c := range []struct {
		name     string
		identity string
		here     Here
		want     Condition
	}{
		{"same boot and namespace", `,"boot":"b1","pidns":"n1"`, Here{Boot: "b1", PIDNS: "n1"}, Running},
		{"another boot session", `,"boot":"b2"`, Here{Boot: "b1", PIDNS: "n1"}, Unknown},
		{"another pid namespace", `,"pidns":"n2"`, Here{Boot: "b1", PIDNS: "n1"}, Unknown},
		{"a run naming neither", ``, Here{Boot: "b1", PIDNS: "n1"}, Running},
		{"a host that cannot read its own", `,"boot":"b1"`, Here{}, Unknown},
	} {
		looked = false
		c.here.Alive, c.here.Now = alive, at
		feed := feedWith(c.identity)
		got := feed.Condition(c.here)
		if got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
		if looked != (c.want == Running) {
			t.Errorf("%s: pid looked up %v", c.name, looked)
		}
		if got == Unknown && (len(feed.Live(got, Here{Now: at})) != 1 || len(feed.LiveActions(got, Here{Now: at})) != 1) {
			t.Errorf("%s: an unknown run shows its records and actions", c.name)
		}
	}
	if c := feedWith(`,"boot":"b2"`).Condition(Here{Boot: "b1", Now: at.Add(WaitingLimit)}); c != Lost {
		t.Errorf("an unknown run whose last line is older than WaitingLimit is %s, want lost", c)
	}
}

func TestHostIdentityIsReadableHere(t *testing.T) {
	h := ThisHost(time.Now())
	switch {
	case runtime.GOOS != "darwin" && runtime.GOOS != "linux":
		t.Skip("no boot session to read on " + runtime.GOOS)
	case h.Boot == "":
		t.Skip("this environment hides its boot session")
	case runtime.GOOS == "linux" && h.PIDNS == "":
		t.Skip("this environment hides its pid namespace")
	}
	if len(h.Boot) != 16 {
		t.Errorf("boot fingerprint %q is not 16 hex digits", h.Boot)
	}
}

func TestReaderCapsLinksActionsAndNotes(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"type":"run","t":"2026-12-14T15:02:03.120Z","feed":"1.0","run":"r1","app":"x","pid":1}` + "\n")
	for i := range MaxLinks + 1 {
		fmt.Fprintf(&b, `{"type":"link","t":"2026-12-14T15:02:04Z","label":"l%d","url":"https://example.com/%d"}`+"\n", i, i)
	}
	for i := range MaxActions + 1 {
		fmt.Fprintf(&b, `{"type":"action","t":"2026-12-14T15:02:04Z","id":"a%d","label":"x","command":"c%d"}`+"\n", i, i)
	}
	b.WriteString(`{"type":"action","t":"2026-12-14T15:02:05Z","id":"a0","label":"x","command":"replaced"}` + "\n")
	for i := range MaxNotes + 1 {
		fmt.Fprintf(&b, `{"type":"note","t":"2026-12-14T15:02:04Z","level":"info","msg":"n%d"}`+"\n", i)
	}
	feed, err := Read(strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if !feed.Truncated || len(feed.Links) != MaxLinks || len(feed.Actions) != MaxActions || len(feed.Notes) != MaxNotes {
		t.Errorf("links %d actions %d notes %d", len(feed.Links), len(feed.Actions), len(feed.Notes))
	}
	if feed.Actions[0].Command != "replaced" {
		t.Errorf("a known action still updates at the cap: %q", feed.Actions[0].Command)
	}
	head := `{"type":"run","t":"2026-12-14T15:02:03.120Z","feed":"1.0","run":"r1","app":"x","pid":1}` + "\n"
	pad := strings.Repeat(strings.Repeat("x", MaxLine-1)+"\n", MaxFileBytes/MaxLine+1)
	tail := `{"type":"end","t":"2026-12-14T15:02:06Z","exit":0,"state":"done","msg":"past the cap"}` + "\n"
	feed, err = Read(strings.NewReader(head + pad + tail))
	if err != nil || !feed.Truncated || feed.End != nil {
		t.Errorf("an end past MaxFileBytes is not read: %v, end %v", err, feed.End)
	}
}

func TestAWriterKeepsToWhatAReaderKeeps(t *testing.T) {
	dir := t.TempDir()
	r, _ := Start(Options{App: "shipit", Getenv: env(map[string]string{EnvDir: dir})})
	var skipped int
	count := func(err error) {
		var tr *TruncatedError
		if errors.As(err, &tr) && tr.Limit != "" && tr.LimitN > 0 && strings.Contains(tr.Error(), "a run keeps at most") {
			skipped++
		}
	}
	for i := range MaxRecords + 5 {
		count(r.Status(Record{ID: fmt.Sprintf("r%d", i), State: Working}))
	}
	for i := range MaxLinks + 5 {
		count(r.Link(Link{Label: fmt.Sprintf("l%d", i), URL: "https://example.com"}))
	}
	for i := range MaxActions + 5 {
		count(r.Action(Action{ID: fmt.Sprintf("a%d", i), Label: "x", Command: fmt.Sprint(i)}))
	}
	for range MaxNotes + 5 {
		count(r.Note(Note{Level: LevelInfo, Msg: "n"}))
	}
	r.End(End{State: Done, Msg: "ok"})
	feed, err := ReadFile(one(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if feed.Truncated || len(feed.Records) != MaxRecords || len(feed.Links) != MaxLinks || len(feed.Actions) != MaxActions || len(feed.Notes) != MaxNotes || feed.End == nil {
		t.Errorf("truncated %v records %d links %d notes %d", feed.Truncated, len(feed.Records), len(feed.Links), len(feed.Notes))
	}
	if skipped != 4*5 {
		t.Errorf("%d skips reported", skipped)
	}
}

func TestAtTheCountsKnownItemsStillUpdateAndAClearFreesRoom(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	r, _ := Start(Options{App: "shipit", Getenv: env(map[string]string{EnvDir: dir}), Now: func() time.Time { at = at.Add(2 * time.Second); return at }})
	for i := range MaxRecords {
		r.Status(Record{ID: fmt.Sprintf("s/%d", i), State: Working})
	}
	for i := range MaxLinks {
		r.Link(Link{Label: fmt.Sprintf("l%d", i), URL: "https://example.com"})
	}
	for i := range MaxActions {
		r.Action(Action{ID: fmt.Sprintf("a%d", i), Label: "x", Command: "c"})
	}
	if err := r.Status(Record{ID: "s/0", State: Done}); err != nil {
		t.Errorf("a known record at the cap: %v", err)
	}
	if err := r.Link(Link{Label: "l0", URL: "https://example.com/new"}); err != nil {
		t.Errorf("a known link at the cap: %v", err)
	}
	if err := r.Action(Action{ID: "a0", Label: "x", Command: "replaced"}); err != nil {
		t.Errorf("a known action at the cap: %v", err)
	}
	if err := r.Status(Record{ID: "t", State: Working}); err == nil {
		t.Error("a new record at the cap is skipped")
	}
	r.Status(Record{ID: "s", State: Clear})
	if err := r.Status(Record{ID: "t", State: Working}); err != nil {
		t.Errorf("a clear frees room: %v", err)
	}
	r.End(End{State: Done, Msg: "ok"})
}

// fakeTimer stands in for time.AfterFunc: it records each arming and stop,
// and fires only when the test says so.
type fakeTimer struct {
	delays []time.Duration
	fires  []func()
	stops  int
}

func (f *fakeTimer) after(d time.Duration, fn func()) func() bool {
	f.delays, f.fires = append(f.delays, d), append(f.fires, fn)
	return func() bool { f.stops++; return true }
}

func TestAHeldReportIsWrittenWithoutAnotherCall(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	timer := &fakeTimer{}
	r, _ := Start(Options{App: "shipit", Getenv: env(map[string]string{EnvDir: dir}), Now: func() time.Time { return at }, AfterFunc: timer.after})
	lines := func() int { b, _ := os.ReadFile(one(t, dir)); return strings.Count(string(b), "\n") }

	r.Status(Record{ID: "a", State: Working, Msg: "a1"}) // a due again at +1s
	at = at.Add(500 * time.Millisecond)
	r.Status(Record{ID: "b", State: Working, Msg: "b1"}) // b due again at +1.5s
	at = at.Add(300 * time.Millisecond)
	r.Status(Record{ID: "a", State: Working, Msg: "a2"}) // held
	at = at.Add(100 * time.Millisecond)
	r.Status(Record{ID: "b", State: Working, Msg: "b2"}) // held, same timer
	if len(timer.fires) != 1 || timer.delays[0] <= 0 || timer.delays[0] > ProgressEvery {
		t.Fatalf("two held reports arm one timer within a second: %v", timer.delays)
	}

	// Fired before the run's clock says anything is due: it rearms, positive.
	timer.fires[0]()
	if len(timer.fires) != 2 || timer.delays[1] <= 0 {
		t.Fatalf("an early fire rearms with a positive delay: %v", timer.delays)
	}
	// At +1.1s a is due and b is not: a is written, and the timer rearms
	// for b.
	at = at.Add(200 * time.Millisecond)
	before := lines()
	timer.fires[1]()
	if lines() != before+1 || len(timer.fires) != 3 {
		t.Fatalf("a due report is written and the timer rearms for the rest: %d lines added, %d arms", lines()-before, len(timer.fires))
	}
	// b is due: written, and with nothing held the timer does not arm again.
	at = at.Add(time.Second)
	timer.fires[2]()
	if len(timer.fires) != 3 {
		t.Errorf("with nothing held the timer arms again")
	}
	feed, _ := ReadFile(one(t, dir))
	if len(feed.Records) != 2 || feed.Records[0].Msg != "a2" || feed.Records[1].Msg != "b2" {
		t.Errorf("the held reports reached the file on their own: %+v", feed.Records)
	}

	// Held again, then the end: End stops the timer, and a late fire does
	// nothing.
	at = at.Add(100 * time.Millisecond)
	r.Status(Record{ID: "b", State: Working, Msg: "b3"}) // within a second of b2
	r.End(End{State: Done, Msg: "ok"})
	if timer.stops != 1 {
		t.Errorf("End stops the running timer: %d stops", timer.stops)
	}
	after := lines()
	timer.fires[len(timer.fires)-1]()
	if lines() != after {
		t.Error("a timer that fires after the end writes nothing")
	}
}

func TestFutureDatedLinesCannotKeepARunLive(t *testing.T) {
	at := time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)
	elsewhere := Here{Boot: "b1", Now: at}
	read := func(lines ...string) *Feed {
		feed, err := Read(strings.NewReader(`{"type":"run","t":"2026-12-14T15:00:00.000Z","feed":"1.0","run":"r1","app":"x","pid":1,"boot":"b2"}` + "\n" + strings.Join(lines, "\n") + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		return feed
	}
	// An ignored line, however dated, neither keeps the run nor ends it.
	kept := `{"type":"status","t":"2026-12-14T15:59:00Z","state":"working"}`
	ignored := `{"type":"status","t":"2100-01-01T00:00:00Z","state":"bogus"}`
	if c := read(kept, ignored).Condition(elsewhere); c != Unknown {
		t.Errorf("an ignored future line moved the run to %s", c)
	}
	at1 := at.Add(futureSlack)
	if c := read(fmt.Sprintf(`{"type":"status","t":%q,"state":"working"}`, stamp(at1))).Condition(elsewhere); c != Unknown {
		t.Errorf("a line exactly futureSlack ahead is %s, want unknown", c)
	}
	if c := read(fmt.Sprintf(`{"type":"status","t":%q,"state":"working"}`, stamp(at1.Add(time.Second)))).Condition(elsewhere); c != Lost {
		t.Errorf("a line past futureSlack ahead is %s, want lost", c)
	}
	end := read(`{"type":"status","t":"2026-12-14T15:00:01Z","id":"g","state":"blocked","kind":"permission"}`,
		`{"type":"action","t":"2026-12-14T15:00:02Z","id":"g","label":"Approve","command":"approve"}`,
		`{"type":"end","t":"2099-01-01T00:00:00Z","exit":0,"state":"blocked","kind":"permission","msg":"waits"}`)
	if end.Waiting(Here{Now: at}) || len(end.LiveActions(Ended, Here{Now: at})) != 0 {
		t.Error("an end dated far ahead keeps no wait live")
	}
}

func TestAHereWithNoCheckUsesAlive(t *testing.T) {
	at := time.Now()
	run := func(pid int, ts time.Time) *Feed {
		boot, pidns := hostIdentity()
		line := fmt.Sprintf(`{"type":"run","t":%q,"feed":"1.0","run":"r1","app":"x","pid":%d,"boot":%q,"pidns":%q}`+"\n", stamp(ts), pid, boot, pidns)
		feed, err := Read(strings.NewReader(line))
		if err != nil {
			t.Fatal(err)
		}
		return feed
	}
	here := ThisHost(at)
	here.Alive = nil
	switch runtime.GOOS {
	case "darwin", "linux", "windows":
	default:
		t.Skip("no start-time reader on " + runtime.GOOS)
	}
	if c := run(os.Getpid(), at).Condition(here); c != Running {
		t.Errorf("this process with no Alive set reads %s, want running", c)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if c := run(cmd.Process.Pid, at).Condition(here); c != Lost {
		t.Errorf("an ended process reads %s, want lost", c)
	}
	if c := run(os.Getpid(), at.Add(futureSlack)).Condition(here); c != Running {
		t.Errorf("a run line exactly futureSlack ahead reads %s, want running", c)
	}
	if c := run(os.Getpid(), at.Add(futureSlack+time.Second)).Condition(here); c != Lost {
		t.Errorf("a run line past futureSlack ahead reads %s, want lost even for a live pid", c)
	}
	if c := run(os.Getpid(), at).Condition(Here{Boot: here.Boot, PIDNS: here.PIDNS}); c != Running {
		t.Errorf("a Here with no Now reads at the current time: %s", c)
	}
}
