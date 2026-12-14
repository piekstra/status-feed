// Package osc7501 builds OSC 7501 (Program Status Protocol) reports, which
// tell a terminal what a program is doing. See
// https://www.superlogical.com/rex/docs/build/program-status (revision 0.4).
package osc7501

import (
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// State is a record's state; Clear removes records instead.
type State string

const (
	Idle    State = "idle"
	Working State = "working"
	Done    State = "done"
	Blocked State = "blocked"
	Error   State = "error"
	Clear   State = "clear"
)

// Kind says what a blocked record waits on.
type Kind string

const (
	Permission Kind = "permission"
	Question   Kind = "question"
	Auth       Kind = "auth"
)

// Limits the protocol sets on decoded text and ids.
const (
	MaxMsg   = 2048
	MaxTitle = 192
	MaxID    = 128
	MaxDepth = 8
)

var name = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,32}$`)

// Report is one report. Every report replaces its record completely, so
// App and Title go in each one. An empty ID addresses the root record.
type Report struct {
	State    State
	ID       string
	Kind     Kind
	Progress *int
	App      string
	Title    string
	Msg      string
}

// Encode builds the escape sequence for r, terminated with ST. Title and Msg
// are cleaned to one line within the protocol's limits.
func Encode(r Report) (string, error) {
	switch r.State {
	case Idle, Working, Done, Blocked, Error, Clear:
	default:
		return "", fmt.Errorf("osc7501: unknown state %q", r.State)
	}
	if r.ID != "" && !ValidID(r.ID) {
		return "", fmt.Errorf("osc7501: id %q is not slash-joined [A-Za-z0-9_.+-]{1,32} segments within %d bytes and %d levels", r.ID, MaxID, MaxDepth)
	}
	if r.State == Clear && (r.Kind != "" || r.Progress != nil || r.App != "" || r.Title != "" || r.Msg != "") {
		return "", errors.New("osc7501: clear takes only an id")
	}
	if r.Kind != "" {
		if r.State != Blocked {
			return "", fmt.Errorf("osc7501: kind goes with blocked, not %s", r.State)
		}
		switch r.Kind {
		case Permission, Question, Auth:
		default:
			return "", fmt.Errorf("osc7501: unknown kind %q", r.Kind)
		}
	}
	if r.Progress != nil {
		if r.State != Working && r.State != Blocked {
			return "", fmt.Errorf("osc7501: progress goes with working or blocked, not %s", r.State)
		}
		if *r.Progress < 0 || *r.Progress > 100 {
			return "", fmt.Errorf("osc7501: progress %d is outside 0 to 100", *r.Progress)
		}
	}
	if r.App != "" && !ValidName(r.App) {
		return "", fmt.Errorf("osc7501: app %q is outside [A-Za-z0-9_.+-]{1,32}", r.App)
	}
	var b strings.Builder
	b.WriteString("\x1b]7501;state=")
	b.WriteString(string(r.State))
	pair := func(key, value string) {
		if value != "" {
			b.WriteString(":" + key + "=" + value)
		}
	}
	pair("id", r.ID)
	pair("kind", string(r.Kind))
	if r.Progress != nil {
		pair("progress", strconv.Itoa(*r.Progress))
	}
	pair("app", r.App)
	pair("title", text(r.Title, MaxTitle))
	pair("msg", text(r.Msg, MaxMsg))
	b.WriteString("\x1b\\")
	return b.String(), nil
}

// ValidID reports whether id is a record id: slash-joined segments of
// [A-Za-z0-9_.+-]{1,32}, at most MaxID bytes and MaxDepth segments. The
// empty id, the root record, is valid.
func ValidID(id string) bool {
	if id == "" {
		return true
	}
	parts := strings.Split(id, "/")
	if len(id) > MaxID || len(parts) > MaxDepth {
		return false
	}
	for _, p := range parts {
		if !name.MatchString(p) {
			return false
		}
	}
	return true
}

// ValidName reports whether s fits the protocol's app and id-segment
// grammar, [A-Za-z0-9_.+-]{1,32}.
func ValidName(s string) bool { return name.MatchString(s) }

// Control reports whether r is a C0 or C1 control character, which no
// decoded text may hold.
func Control(r rune) bool { return r < 0x20 || (r >= 0x7f && r <= 0x9f) }

// Bidi reports whether r is a bidirectional embedding, override or isolate
// control, which can make displayed text read differently from its bytes.
func Bidi(r rune) bool { return (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) }

// Clean makes s one line of at most limit bytes: control characters become
// spaces, bidirectional controls are dropped, whitespace collapses, and text
// over the limit is cut at a character boundary to end in an ellipsis.
func Clean(s string, limit int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.Map(func(r rune) rune {
		switch {
		case Bidi(r):
			return -1
		case Control(r):
			return ' '
		}
		return r
	}, s)
	return Cut(strings.Join(strings.Fields(s), " "), limit)
}

// Cut shortens s to at most limit bytes at a character boundary, ending in
// an ellipsis when it cuts.
func Cut(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	const ellipsis = "…"
	if limit < len(ellipsis) {
		return ""
	}
	n := limit - len(ellipsis)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + ellipsis
}

// text cleans s and base64-encodes it for a report.
func text(s string, limit int) string {
	s = Clean(s, limit)
	if s == "" {
		return ""
	}
	return base64.StdEncoding.EncodeToString([]byte(s))
}
