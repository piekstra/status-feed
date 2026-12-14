// Package statusfeed writes and reads status feeds: one JSON-lines file per
// run of a command-line program, in a directory its host names with
// STATUS_FEED_DIR, carrying OSC 7501 records plus links, actions, notes and
// the run's end. SPEC.md in this module is the format.
package statusfeed

import (
	"time"

	"github.com/piekstra/status-feed/osc7501"
)

// Version is the feed format version this package writes and reads.
const Version = "1.0"

// Environment variables the format defines.
const (
	EnvDir    = "STATUS_FEED_DIR"
	EnvParent = "STATUS_FEED_PARENT"
)

// originVars are the environment variables a run line records under origin,
// so a host can tie a run to an agent's session or tool call.
var originVars = []string{"TRACEPARENT", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "CODEX_TOOL_CALL_ID"}

// State is a record's or a run's state, as OSC 7501 defines it.
type State string

const (
	Idle    State = "idle"
	Working State = "working"
	Blocked State = "blocked"
	Done    State = "done"
	Error   State = "error"
	// Clear is not a state a record holds: it removes the record and every
	// record beneath it.
	Clear State = "clear"
)

// Kind says what a blocked record waits on.
type Kind string

const (
	Permission Kind = "permission"
	Question   Kind = "question"
	Auth       Kind = "auth"
)

// Level is a note's severity.
type Level string

const (
	LevelInfo  Level = "info"
	LevelWarn  Level = "warn"
	LevelError Level = "error"
)

// Limits from SPEC.md, in bytes unless named otherwise.
const (
	MaxLine    = 8192
	MaxTitle   = osc7501.MaxTitle
	MaxMsg     = osc7501.MaxMsg
	MaxDetail  = 4096
	MaxCommand = 2048
	MaxURL     = 2048
	MaxFile    = 1024
	MaxUnit    = 32
	MaxVersion = 64
	MaxOrigin  = 256
	MaxOutcome = 32  // keys
	MaxScalar  = 256 // a string outcome value
)

// MaxIdentity is the longest boot or pid-namespace identity.
const MaxIdentity = 64

// What a writer keeps its file to, so its end line always fits under what a
// reader reads: past WriterBudget it writes only changes of state, actions
// and the end, and it keeps the last MaxLine bytes for the end line. It writes
// a record's progress-only changes at most once a ProgressEvery.
const (
	WriterBudget  = MaxFileBytes - 1<<20
	ProgressEvery = time.Second
)

// WaitingLimit is how long after a blocked end the reference reader keeps
// its wait live when the end names no expiry.
const WaitingLimit = 24 * time.Hour

// What a reader keeps of one file, so a feed that grows without end cannot
// exhaust a host's memory, and what a writer keeps to, so a conforming feed
// never reaches them: past any of them a reader stops reading or keeping
// more and marks the feed Truncated, and a writer skips the line.
const (
	MaxFileBytes = 16 << 20
	MaxRecords   = 256
	MaxLinks     = 256
	MaxActions   = 256
	MaxNotes     = 1024
	MaxIgnored   = 1024
)

// RunInfo is a feed's first line.
type RunInfo struct {
	Feed    string `json:"feed"`
	Run     string `json:"run"`
	App     string `json:"app"`
	Version string `json:"version,omitempty"`
	Title   string `json:"title,omitempty"`
	PID     int    `json:"pid"`
	// Boot and PIDNS identify where PID means something: the writer's boot
	// session and, on Linux, its pid namespace. A host whose own differ
	// cannot check the pid.
	Boot   string            `json:"boot,omitempty"`
	PIDNS  string            `json:"pidns,omitempty"`
	Parent string            `json:"parent,omitempty"`
	Origin map[string]string `json:"origin,omitempty"`
	T      string            `json:"t"`
}

// Record is one OSC 7501 record. An empty ID is the root record.
type Record struct {
	ID       string `json:"id,omitempty"`
	State    State  `json:"state"`
	Kind     Kind   `json:"kind,omitempty"`
	Progress *int   `json:"progress,omitempty"`
	Done     *int   `json:"done,omitempty"`
	Total    *int   `json:"total,omitempty"`
	Unit     string `json:"unit,omitempty"`
	Title    string `json:"title,omitempty"`
	Msg      string `json:"msg,omitempty"`
	T        string `json:"t,omitempty"`
}

// Link is a place to look for a record, or for the run when ID is empty.
type Link struct {
	ID    string `json:"id,omitempty"`
	Rel   string `json:"rel,omitempty"`
	Label string `json:"label"`
	URL   string `json:"url"`
	T     string `json:"t,omitempty"`
}

// Action is what would unblock a blocked record. Hosts show it; they never
// run it on their own.
type Action struct {
	ID      string `json:"id,omitempty"`
	Label   string `json:"label"`
	Command string `json:"command,omitempty"`
	URL     string `json:"url,omitempty"`
	T       string `json:"t,omitempty"`
}

// Note is a milestone or a diagnostic.
type Note struct {
	ID     string `json:"id,omitempty"`
	Level  Level  `json:"level"`
	Msg    string `json:"msg"`
	Detail string `json:"detail,omitempty"`
	File   string `json:"file,omitempty"`
	Line   int    `json:"line,omitempty"`
	T      string `json:"t,omitempty"`
}

// End is a run's last line. Outcome values are strings, numbers or booleans.
type End struct {
	Exit  int   `json:"exit"`
	State State `json:"state"`
	// Kind goes with an end state of Blocked: what the work the program left
	// running waits on.
	Kind Kind `json:"kind,omitempty"`
	// Expires goes with an end state of Blocked: when, as an RFC 3339 time,
	// a host stops showing the wait as live. Absent, a host decides; the
	// reference reader allows WaitingLimit after the end.
	Expires string         `json:"expires,omitempty"`
	Msg     string         `json:"msg"`
	Outcome map[string]any `json:"outcome,omitempty"`
	T       string         `json:"t,omitempty"`
}

// Percent is done out of total as a whole percentage, or nil when total is
// not positive.
func Percent(done, total int) *int {
	if total <= 0 {
		return nil
	}
	p := min(max(done*100/total, 0), 100)
	return &p
}
