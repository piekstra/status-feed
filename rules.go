package statusfeed

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	segment   = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,32}$`)
	runID     = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,63}$`)
	relToken  = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	outcomeID = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
)

const (
	maxID    = 128
	maxDepth = 8
)

// ValidID reports whether id is a record id: slash-joined segments of
// [A-Za-z0-9_.+-]{1,32}, at most 128 bytes and 8 segments. The empty id,
// the root record, is valid.
func ValidID(id string) bool {
	if id == "" {
		return true
	}
	parts := strings.Split(id, "/")
	if len(id) > maxID || len(parts) > maxDepth {
		return false
	}
	for _, p := range parts {
		if !segment.MatchString(p) {
			return false
		}
	}
	return true
}

// ValidApp reports whether app fits OSC 7501's app grammar.
func ValidApp(app string) bool { return segment.MatchString(app) }

// ValidRunID reports whether id can name a run and its file.
func ValidRunID(id string) bool { return runID.MatchString(id) }

// ValidURL reports whether u is an absolute http or https URL within the
// length limit.
func ValidURL(u string) bool {
	if u == "" || len(u) > MaxURL {
		return false
	}
	p, err := url.Parse(u)
	return err == nil && (p.Scheme == "https" || p.Scheme == "http") && p.Host != ""
}

func control(r rune) bool { return r < 0x20 || (r >= 0x7f && r <= 0x9f) }

// Clean makes s fit a one-line text field: control characters become
// spaces, whitespace collapses, and text over limit bytes is cut at a
// character boundary to end in an ellipsis.
func Clean(s string, limit int) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if control(r) {
			return ' '
		}
		return r
	}, s)
	return cut(strings.Join(strings.Fields(s), " "), limit)
}

// CleanDetail is Clean for a note's detail, which keeps line feeds and tabs.
func CleanDetail(s string, limit int) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && control(r) {
			return ' '
		}
		return r
	}, s)
	return cut(strings.TrimSpace(s), limit)
}

func cut(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	const ellipsis = "…"
	n := limit - len(ellipsis)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + ellipsis
}

// textOK reports whether s is valid text for a field of limit bytes.
func textOK(s string, limit int, multiline bool) bool {
	if len(s) > limit || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if multiline && (r == '\n' || r == '\t') {
			continue
		}
		if control(r) {
			return false
		}
	}
	return true
}

// checkRecord applies the status rules that are not about text.
func checkRecord(r Record) error {
	if !ValidID(r.ID) {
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
	if r.Kind != "" {
		if r.State != Blocked {
			return fmt.Errorf("kind goes with blocked, not %s", r.State)
		}
		switch r.Kind {
		case Permission, Question, Auth:
		default:
			return fmt.Errorf("unknown kind %q", r.Kind)
		}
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
	return nil
}

func checkEndState(s State) error {
	switch s {
	case Done, Error, Idle:
		return nil
	}
	return fmt.Errorf("end state %q is not done, error or idle", s)
}

func checkLevel(l Level) error {
	switch l {
	case Info, Warn, Fatal:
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
				return fmt.Errorf("outcome %s is not one line of at most %d bytes", k, MaxScalar)
			}
		case bool, float64, int, int64, uint, uint64, float32, int32, uint32:
		default:
			return fmt.Errorf("outcome %s is not a string, number or boolean", k)
		}
	}
	return nil
}
