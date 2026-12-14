package statusfeed

import (
	"os"
	"testing"
)

// TestWriteSampleFeed writes a feed with every line type into the directory
// STATUSFEED_SAMPLE_DIR names, so CI can check that readers in other
// languages read what this package writes. Without the variable it skips.
func TestWriteSampleFeed(t *testing.T) {
	dir := os.Getenv("STATUSFEED_SAMPLE_DIR")
	if dir == "" {
		t.Skip("STATUSFEED_SAMPLE_DIR is not set")
	}
	r, err := Start(Options{App: "go-sample", Version: "1.0.0", Title: "release api 2.4.1 to production", Getenv: func(k string) string {
		return map[string]string{EnvDir: dir, EnvParent: "20261214T150101Z-release_sh-48100-0f0f"}[k]
	}})
	if err != nil || !r.Enabled() {
		t.Fatalf("start: %v, enabled %v", err, r.Enabled())
	}
	done, total := 3, 5
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(r.Status(Record{State: Working, Title: "api to production", Msg: "Releasing api"}))
	must(r.Status(Record{ID: "api/infra", State: Working, Done: &done, Total: &total, Unit: "tasks", Title: "Infra"}))
	must(r.Link(Link{ID: "api", Rel: "run", Label: "Deploy workflow run", URL: "https://example.com/runs/9123"}))
	must(r.Note(Note{ID: "api", Level: LevelWarn, Msg: "Little traffic before 9am", Detail: "line one\n\tline two", File: "deploy.yaml", Line: 12}))
	must(r.Status(Record{ID: "api/gate", State: Blocked, Kind: Permission, Title: "Gate", Msg: "Waits on environment protection"}))
	must(r.Action(Action{ID: "api/gate", Label: "Approve the production apply", Command: "shipit approve 11f72f"}))
	must(r.Status(Record{ID: "api/old", State: Working}))
	must(r.Status(Record{ID: "api/old", State: Clear}))
	must(r.End(End{State: Blocked, Kind: Permission, Msg: "Waits on environment protection", Outcome: map[string]any{"verdict": "waiting_approval", "tasks": 5, "rolled_back": false}}))
}
