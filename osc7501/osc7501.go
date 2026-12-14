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
	maxID    = 128
	maxDepth = 8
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
	if r.ID != "" && !validID(r.ID) {
		return "", fmt.Errorf("osc7501: id %q is not slash-joined [A-Za-z0-9_.+-]{1,32} segments within %d bytes and %d levels", r.ID, maxID, maxDepth)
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
	if r.App != "" && !name.MatchString(r.App) {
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

func validID(id string) bool {
	parts := strings.Split(id, "/")
	if len(id) > maxID || len(parts) > maxDepth {
		return false
	}
	for _, p := range parts {
		if !name.MatchString(p) {
			return false
		}
	}
	return true
}

// text cleans s to one line of at most limit bytes and base64-encodes it.
// Terminals refuse a report whose decoded text holds a control character.
func text(s string, limit int) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > limit {
		const ellipsis = "…"
		n := limit - len(ellipsis)
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n] + ellipsis
	}
	if s == "" {
		return ""
	}
	return base64.StdEncoding.EncodeToString([]byte(s))
}
