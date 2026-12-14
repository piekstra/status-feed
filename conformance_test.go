package statusfeed

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/conformance/*.expected.json from the reader")

// notFeed is the expected state of a file a reader ignores whole.
type notFeed struct {
	NotFeed bool `json:"not_feed"`
}

// lineOnly is an ignored line as the fixtures record it: the reason is this
// library's wording, not part of the format, so it stays out of them.
type lineOnly struct {
	Line int `json:"line"`
}

// contract is a Feed with ignored lines reduced to their numbers.
type contract struct {
	*Feed
	Ignored []lineOnly `json:"ignored"`
}

func TestConformance(t *testing.T) {
	feeds, _ := filepath.Glob("testdata/conformance/*.jsonl")
	if len(feeds) == 0 {
		t.Fatal("no conformance feeds")
	}
	expected, _ := filepath.Glob("testdata/conformance/*.expected.json")
	for _, e := range expected {
		if _, err := os.Stat(strings.TrimSuffix(e, ".expected.json") + ".jsonl"); err != nil {
			t.Errorf("%s has no feed beside it", e)
		}
	}
	for _, path := range feeds {
		name := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		t.Run(name, func(t *testing.T) {
			// Read, not ReadFile: fixture names describe the case, not the run.
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			feed, err := Read(file)
			var got any
			if err != nil {
				if !errors.Is(err, ErrNotFeed) {
					t.Fatal(err)
				}
				got = notFeed{NotFeed: true}
			} else {
				c := contract{Feed: feed, Ignored: []lineOnly{}}
				for _, p := range feed.Ignored {
					c.Ignored = append(c.Ignored, lineOnly{Line: p.Line})
				}
				got = c
			}
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(false)
			enc.SetIndent("", "  ")
			if err := enc.Encode(got); err != nil {
				t.Fatal(err)
			}
			want := strings.TrimSuffix(path, ".jsonl") + ".expected.json"
			if *update {
				if err := os.WriteFile(want, buf.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			expected, err := os.ReadFile(want)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(buf.Bytes(), expected) {
				t.Errorf("state differs from %s:\n%s", want, buf.String())
			}
		})
	}
}
