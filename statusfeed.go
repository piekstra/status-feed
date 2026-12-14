// Package statusfeed writes and reads status feeds: one JSON-lines file per
// run of a command-line program, in a directory its host names with
// STATUS_FEED_DIR, carrying OSC 7501 records plus links, actions, notes and
// the run's end. SPEC.md in this module is the format.
package statusfeed

// Version is the feed format version this package writes and reads.
const Version = "1.0"

// Environment variables the format defines.
const (
	EnvDir    = "STATUS_FEED_DIR"
	EnvParent = "STATUS_FEED_PARENT"
)

var originVars = []string{"TRACEPARENT", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "CODEX_TOOL_CALL_ID"}

// OriginVars are the environment variables a run line records under origin,
// so a host can tie a run to an agent's session or tool call.
func OriginVars() []string { return append([]string(nil), originVars...) }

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
	Info  Level = "info"
	Warn  Level = "warn"
	Fatal Level = "error"
)

// Limits from SPEC.md, in bytes unless named otherwise.
const (
	MaxLine    = 8192
	MaxTitle   = 192
	MaxMsg     = 2048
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

// RunInfo is a feed's first line.
type RunInfo struct {
	Feed    string            `json:"feed"`
	Run     string            `json:"run"`
	App     string            `json:"app"`
	Version string            `json:"version,omitempty"`
	Title   string            `json:"title,omitempty"`
	PID     int               `json:"pid"`
	Parent  string            `json:"parent,omitempty"`
	Origin  map[string]string `json:"origin,omitempty"`
	T       string            `json:"t"`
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
	Exit    int            `json:"exit"`
	State   State          `json:"state"`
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
