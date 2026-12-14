package statusfeed

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"unicode"

	"github.com/piekstra/status-feed/osc7501"
)

// A status record the feed accepts is one OSC 7501 accepts too, so the
// terminal mirror never drops a report the feed kept, and the reverse.
func TestRecordRulesMatchOSC7501(t *testing.T) {
	p, over := 40, 140
	records := []Record{
		{State: Working},
		{State: Working, Progress: &p, Title: "Deploy", Msg: "Rolling out"},
		{State: Blocked, Kind: Permission, Progress: &p},
		{State: Blocked, Kind: "later"},
		{State: Working, Kind: Auth},
		{State: Done, Progress: &p},
		{State: Working, Progress: &over},
		{State: "paused"},
		{ID: "deploy/us-east", State: Error},
		{ID: "a//b", State: Working},
		{ID: "x/x/x/x/x/x/x/x/x", State: Working},
		{ID: "deploy", State: Clear},
		{State: Clear, Msg: "bye"},
		{State: Idle},
	}
	for _, r := range records {
		feedErr := checkRecord(r)
		_, termErr := osc7501.Encode(osc7501.Report{State: osc7501.State(r.State), ID: r.ID, Kind: osc7501.Kind(r.Kind), Progress: r.Progress, Title: r.Title, Msg: r.Msg})
		if (feedErr == nil) != (termErr == nil) {
			t.Errorf("%+v: feed says %v, OSC 7501 says %v", r, feedErr, termErr)
		}
	}
}

// The Rust crate pins the same value, so a run written by either language
// reads as written on this host by the other.
func TestFingerprintMatchesTheRustCrate(t *testing.T) {
	if got := fingerprint("boot", "abc"); got != "f72d0f7d1cbd172e" {
		t.Errorf(`fingerprint("boot", "abc") = %q, want "f72d0f7d1cbd172e"`, got)
	}
	if got := fingerprint("boot", ""); got != "" {
		t.Errorf("an unreadable identity fingerprints as %q, want empty", got)
	}
}

// testdata/unicode-cf.txt is the Cf table the Rust crate copies; a Go
// toolchain with a newer Unicode that moves a character in or out of Cf
// fails here, so both languages refuse the same commands.
func TestFormatCharactersMatchTheTable(t *testing.T) {
	b, err := os.ReadFile("testdata/unicode-cf.txt")
	if err != nil {
		t.Fatal(err)
	}
	var file []string
	for _, line := range strings.Split(string(b), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			file = append(file, line)
		}
	}
	var runs [][2]rune
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !unicode.Is(unicode.Cf, r) {
			continue
		}
		if n := len(runs); n > 0 && runs[n-1][1] == r-1 {
			runs[n-1][1] = r
		} else {
			runs = append(runs, [2]rune{r, r})
		}
	}
	var want []string
	for _, x := range runs {
		want = append(want, fmt.Sprintf("%04X..%04X", x[0], x[1]))
	}
	if strings.Join(file, "\n") != strings.Join(want, "\n") {
		t.Errorf("Unicode %s's Cf differs from testdata/unicode-cf.txt; update it and rules.rs to:\n%s", unicode.Version, strings.Join(want, "\n"))
	}
}
