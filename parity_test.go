package statusfeed

import (
	"testing"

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
