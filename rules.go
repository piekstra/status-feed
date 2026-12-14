package statusfeed

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/piekstra/status-feed/osc7501"
)

// The rules here are the ones SPEC.md states. The writer cleans text and
// then calls them; the reader calls them on every line, so the two cannot
// disagree. Record ids, app names and text cleaning come from osc7501.

var (
	runID     = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,63}$`)
	feedVer   = regexp.MustCompile(`^[0-9]+\.[0-9]+$`)
	originKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	relToken  = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	outcomeID = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
)

// validID reports whether id is a record id; the empty id is the root.
func validID(id string) bool { return osc7501.ValidID(id) }

// validApp reports whether app fits OSC 7501's app grammar.
func validApp(app string) bool { return osc7501.ValidName(app) }

// ValidRunID reports whether id can name a run and its file.
func ValidRunID(id string) bool { return runID.MatchString(id) }

// validURL reports whether u is an absolute http or https URL within the
// length limit, with no control, bidirectional or invisible characters.
func validURL(u string) bool {
	if u == "" || !commandOK(u, MaxURL) {
		return false
	}
	p, err := url.Parse(u)
	return err == nil && (p.Scheme == "https" || p.Scheme == "http") && p.Host != ""
}

// clean makes s fit a one-line text field: control characters become
// spaces, bidirectional controls are dropped, whitespace collapses, and
// text over limit bytes is cut to end in an ellipsis.
func clean(s string, limit int) string { return osc7501.Clean(s, limit) }

// cleanDetail is clean for a note's detail, which keeps line feeds and tabs.
func cleanDetail(s string, limit int) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case osc7501.Bidi(r):
			return -1
		case osc7501.Control(r):
			return ' '
		}
		return r
	}, s)
	return osc7501.Cut(strings.TrimSpace(s), limit)
}

func cut(s string, limit int) string { return osc7501.Cut(s, limit) }

// textOK reports whether s is valid for a string field of limit bytes: UTF-8
// with no control characters (line feeds and tabs allowed when multiline)
// and no bidirectional controls.
func textOK(s string, limit int, multiline bool) bool {
	if len(s) > limit || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if multiline && (r == '\n' || r == '\t') {
			continue
		}
		if osc7501.Control(r) || osc7501.Bidi(r) {
			return false
		}
	}
	return true
}

// commandOK is textOK for a command or URL a user may run or open: no
// invisible format characters at all, so what is shown is what runs.
func commandOK(s string, limit int) bool {
	if !textOK(s, limit, false) {
		return false
	}
	for _, r := range s {
		if unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

func checkRun(r RunInfo) error {
	major, _, _ := strings.Cut(r.Feed, ".")
	switch {
	case !feedVer.MatchString(r.Feed):
		return fmt.Errorf("feed %q is not MAJOR.MINOR", r.Feed)
	case major != strings.SplitN(Version, ".", 2)[0]:
		return fmt.Errorf("feed major version %s is not one this reader knows", major)
	case !ValidRunID(r.Run):
		return fmt.Errorf("run %q is not a run id", r.Run)
	case !validApp(r.App):
		return fmt.Errorf("app %q is outside [A-Za-z0-9_.+-]{1,32}", r.App)
	case r.PID <= 0:
		return errors.New("pid is missing")
	case r.Parent != "" && !ValidRunID(r.Parent):
		return fmt.Errorf("parent %q is not a run id", r.Parent)
	case !textOK(r.Boot, MaxIdentity, false) || !textOK(r.PIDNS, MaxIdentity, false):
		return errors.New("boot or pidns is over its limit or holds control characters")
	case !textOK(r.Title, MaxTitle, false) || !textOK(r.Version, MaxVersion, false):
		return errors.New("title or version is over its limit or holds control characters")
	}
	for k, v := range r.Origin {
		if !originKey.MatchString(k) {
			return fmt.Errorf("origin key %q is not an environment variable name", k)
		}
		if !textOK(v, MaxOrigin, false) {
			return fmt.Errorf("origin %s is over its limit or holds control characters", k)
		}
	}
	return nil
}

// checkRecord applies the status rules.
func checkRecord(r Record) error {
	if !validID(r.ID) {
		return fmt.Errorf("id %q is not a record id", r.ID)
	}
	switch r.State {
	case Idle, Working, Blocked, Done, Error:
	case Clear:
		if r.Kind != "" || r.Progress != nil || r.Done != nil || r.Total != nil || r.Unit != "" || r.Title != "" || r.Msg != "" {
			return errors.New("clear takes only an id")
		}
		return nil
	default:
		return fmt.Errorf("unknown state %q", r.State)
	}
	if err := checkKind(r.State, r.Kind); err != nil {
		return err
	}
	active := r.State == Working || r.State == Blocked
	if r.Progress != nil {
		if !active {
			return fmt.Errorf("progress goes with working or blocked, not %s", r.State)
		}
		if *r.Progress < 0 || *r.Progress > 100 {
			return fmt.Errorf("progress %d is outside 0 to 100", *r.Progress)
		}
	}
	if (r.Done == nil) != (r.Total == nil) {
		return errors.New("done and total go together")
	}
	if r.Done != nil {
		if !active {
			return fmt.Errorf("done and total go with working or blocked, not %s", r.State)
		}
		if *r.Total <= 0 || *r.Done < 0 || *r.Done > *r.Total {
			return fmt.Errorf("done %d of total %d is out of range", *r.Done, *r.Total)
		}
	}
	if r.Unit != "" && r.Done == nil {
		return errors.New("unit goes with done and total")
	}
	if !textOK(r.Title, MaxTitle, false) || !textOK(r.Msg, MaxMsg, false) || !textOK(r.Unit, MaxUnit, false) {
		return errors.New("title, msg or unit is over its limit or holds control characters")
	}
	return nil
}

func checkLink(l Link) error {
	switch {
	case !validID(l.ID):
		return fmt.Errorf("id %q is not a record id", l.ID)
	case l.Rel != "" && !relToken.MatchString(l.Rel):
		return fmt.Errorf("rel %q is outside [a-z0-9_-]{1,32}", l.Rel)
	case l.Label == "" || !textOK(l.Label, MaxTitle, false):
		return errors.New("label is missing, over its limit or holds control characters")
	case !validURL(l.URL):
		return errors.New("url is not an absolute http or https URL")
	}
	return nil
}

func checkAction(a Action) error {
	switch {
	case !validID(a.ID):
		return fmt.Errorf("id %q is not a record id", a.ID)
	case a.Label == "" || !textOK(a.Label, MaxTitle, false):
		return errors.New("label is missing, over its limit or holds control characters")
	case a.Command == "" && a.URL == "":
		return errors.New("an action needs a command or a url")
	case a.Command != "" && !commandOK(a.Command, MaxCommand):
		return errors.New("command is not one line within its limit, or holds control, bidirectional or invisible characters")
	case a.URL != "" && !validURL(a.URL):
		return errors.New("url is not an absolute http or https URL")
	}
	return nil
}

func checkNote(n Note) error {
	switch {
	case !validID(n.ID):
		return fmt.Errorf("id %q is not a record id", n.ID)
	case checkLevel(n.Level) != nil:
		return checkLevel(n.Level)
	case n.Msg == "" || !textOK(n.Msg, MaxMsg, false):
		return errors.New("msg is missing, over its limit or holds control characters")
	case !textOK(n.Detail, MaxDetail, true) || !textOK(n.File, MaxFile, false):
		return errors.New("detail or file is over its limit or holds control characters")
	case n.Line < 0:
		return errors.New("line is below 1")
	}
	return nil
}

func checkEnd(e End) error {
	if err := checkEndState(e.State); err != nil {
		return err
	}
	if err := checkKind(e.State, e.Kind); err != nil {
		return err
	}
	if e.Expires != "" {
		if e.State != Blocked {
			return fmt.Errorf("expires goes with blocked, not %s", e.State)
		}
		if _, err := time.Parse(time.RFC3339Nano, e.Expires); err != nil {
			return fmt.Errorf("expires %q is not an RFC 3339 time", e.Expires)
		}
	}
	if e.Msg == "" || !textOK(e.Msg, MaxMsg, false) {
		return errors.New("msg is missing, over its limit or holds control characters")
	}
	return checkOutcome(e.Outcome)
}

// checkKind applies the rule records and ends share: a kind goes with
// blocked only, and is one the format defines.
func checkKind(s State, k Kind) error {
	if k == "" {
		return nil
	}
	if s != Blocked {
		return fmt.Errorf("kind goes with blocked, not %s", s)
	}
	switch k {
	case Permission, Question, Auth:
		return nil
	}
	return fmt.Errorf("unknown kind %q", k)
}

func checkEndState(s State) error {
	switch s {
	case Done, Error, Idle, Blocked:
		return nil
	}
	return fmt.Errorf("end state %q is not done, error, idle or blocked", s)
}

func checkLevel(l Level) error {
	switch l {
	case LevelInfo, LevelWarn, LevelError:
		return nil
	}
	return fmt.Errorf("unknown level %q", l)
}

// checkOutcome applies the outcome rules: at most 32 keys of [a-z0-9_]{1,32},
// each a string of at most 256 bytes, a number or a boolean.
func checkOutcome(o map[string]any) error {
	if len(o) > MaxOutcome {
		return fmt.Errorf("outcome has %d keys, over %d", len(o), MaxOutcome)
	}
	for k, v := range o {
		if !outcomeID.MatchString(k) {
			return fmt.Errorf("outcome key %q is outside [a-z0-9_]{1,32}", k)
		}
		switch v := v.(type) {
		case string:
			if !textOK(v, MaxScalar, false) {
				return fmt.Errorf("outcome %s is over %d bytes or holds control characters", k, MaxScalar)
			}
		case float64:
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return fmt.Errorf("outcome %s is not a finite number", k)
			}
		case float32:
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				return fmt.Errorf("outcome %s is not a finite number", k)
			}
		case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		default:
			return fmt.Errorf("outcome %s is not a string, number or boolean", k)
		}
	}
	return nil
}
