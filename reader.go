package statusfeed

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

// ErrNotFeed means a file's first line is not a run line this package can
// read; SPEC.md has a host ignore such a file.
var ErrNotFeed = errors.New("statusfeed: not a status feed")

// Problem is a line a reader ignored because it broke a rule.
type Problem struct {
	Line   int    `json:"line"`
	Reason string `json:"reason"`
}

// Feed is the state a reader derives from a feed's lines: records by id,
// links, the latest action per record, notes and the end.
type Feed struct {
	Run     RunInfo   `json:"run"`
	Records []Record  `json:"records"`
	Links   []Link    `json:"links"`
	Actions []Action  `json:"actions"`
	Notes   []Note    `json:"notes"`
	End     *End      `json:"end"`
	Ignored []Problem `json:"ignored"`
	// Partial is set when the last line had no line feed yet and was left
	// unread, as a writer may still be writing it.
	Partial bool `json:"partial,omitempty"`
}

// ReadFile reads the feed at path without following a symbolic link.
func ReadFile(path string) (*Feed, error) {
	f, err := openNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Read(f)
}

// Read derives a feed's state from its lines. It returns ErrNotFeed (wrapped
// with the reason) when the first line is not a valid run line of a known
// major version; every later line that breaks a rule is listed in Ignored.
func Read(r io.Reader) (*Feed, error) {
	br := bufio.NewReader(r)
	feed := &Feed{Records: []Record{}, Links: []Link{}, Actions: []Action{}, Notes: []Note{}, Ignored: []Problem{}}
	records := map[string]Record{}
	n := 0
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] != '\n' {
			feed.Partial = true
			break
		}
		if len(line) > 0 {
			n++
			reason := feed.apply(n, line, records)
			if n == 1 && reason != "" {
				return nil, fmt.Errorf("%w: line 1: %s", ErrNotFeed, reason)
			}
			if reason != "" {
				feed.Ignored = append(feed.Ignored, Problem{Line: n, Reason: reason})
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if n == 0 {
		return nil, fmt.Errorf("%w: no complete line", ErrNotFeed)
	}
	ids := make([]string, 0, len(records))
	for id := range records {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		feed.Records = append(feed.Records, records[id])
	}
	return feed, nil
}

// apply folds one line into the feed and returns why it was ignored, or "".
func (f *Feed) apply(n int, line []byte, records map[string]Record) string {
	if len(line) > MaxLine {
		return fmt.Sprintf("over %d bytes", MaxLine)
	}
	var head struct {
		Type *string `json:"type"`
		T    *string `json:"t"`
	}
	if err := strict(line, &head); err != nil {
		return err.Error()
	}
	if head.Type == nil || head.T == nil {
		return "no type or no t"
	}
	if _, err := time.Parse(time.RFC3339Nano, *head.T); err != nil {
		return fmt.Sprintf("t %q is not an RFC 3339 time", *head.T)
	}
	kind := *head.Type
	if n == 1 {
		if kind != "run" {
			return "the first line is not a run line"
		}
		return f.applyRun(line)
	}
	if kind == "run" {
		return "a feed has one run line"
	}
	if f.End != nil {
		return "a line after the end"
	}
	switch kind {
	case "status":
		var r Record
		if err := strict(line, &r); err != nil {
			return err.Error()
		}
		if err := checkRecord(r); err != nil {
			return err.Error()
		}
		if !textOK(r.Title, MaxTitle, false) || !textOK(r.Msg, MaxMsg, false) || !textOK(r.Unit, MaxUnit, false) {
			return "title, msg or unit is not one line within its limit"
		}
		if r.State == Clear {
			f.clear(r.ID, records)
			return ""
		}
		records[r.ID] = r
	case "link":
		var l Link
		if err := strict(line, &l); err != nil {
			return err.Error()
		}
		switch {
		case !ValidID(l.ID):
			return fmt.Sprintf("id %q is not a record id", l.ID)
		case l.Rel != "" && !relToken.MatchString(l.Rel):
			return fmt.Sprintf("rel %q is outside [a-z0-9_-]{1,32}", l.Rel)
		case l.Label == "" || !textOK(l.Label, MaxTitle, false):
			return "label is missing or not one line within its limit"
		case !ValidURL(l.URL):
			return "url is not an absolute http or https URL"
		}
		for i, old := range f.Links {
			if old.ID == l.ID && ((l.Rel != "" && old.Rel == l.Rel) || (l.Rel == "" && old.Rel == "" && old.Label == l.Label)) {
				f.Links[i] = l
				return ""
			}
		}
		f.Links = append(f.Links, l)
	case "action":
		var a Action
		if err := strict(line, &a); err != nil {
			return err.Error()
		}
		switch {
		case !ValidID(a.ID):
			return fmt.Sprintf("id %q is not a record id", a.ID)
		case a.Label == "" || !textOK(a.Label, MaxTitle, false):
			return "label is missing or not one line within its limit"
		case a.Command == "" && a.URL == "":
			return "an action needs a command or a url"
		case !textOK(a.Command, MaxCommand, false):
			return "command is not one line within its limit"
		case a.URL != "" && !ValidURL(a.URL):
			return "url is not an absolute http or https URL"
		}
		for i, old := range f.Actions {
			if old.ID == a.ID {
				f.Actions[i] = a
				return ""
			}
		}
		f.Actions = append(f.Actions, a)
	case "note":
		var nt Note
		if err := strict(line, &nt); err != nil {
			return err.Error()
		}
		switch {
		case !ValidID(nt.ID):
			return fmt.Sprintf("id %q is not a record id", nt.ID)
		case checkLevel(nt.Level) != nil:
			return checkLevel(nt.Level).Error()
		case nt.Msg == "" || !textOK(nt.Msg, MaxMsg, false):
			return "msg is missing or not one line within its limit"
		case !textOK(nt.Detail, MaxDetail, true) || !textOK(nt.File, MaxFile, false):
			return "detail or file is over its limit or holds control characters"
		case nt.Line < 0:
			return "line is below 1"
		}
		f.Notes = append(f.Notes, nt)
	case "end":
		var e End
		if err := strict(line, &e); err != nil {
			return err.Error()
		}
		var fields map[string]json.RawMessage
		json.Unmarshal(line, &fields)
		if _, ok := fields["exit"]; !ok {
			return "end has no exit"
		}
		switch {
		case checkEndState(e.State) != nil:
			return checkEndState(e.State).Error()
		case e.Msg == "" || !textOK(e.Msg, MaxMsg, false):
			return "msg is missing or not one line within its limit"
		case checkOutcome(e.Outcome) != nil:
			return checkOutcome(e.Outcome).Error()
		}
		f.End = &e
	}
	return ""
}

func (f *Feed) applyRun(line []byte) string {
	var r RunInfo
	if err := strict(line, &r); err != nil {
		return err.Error()
	}
	major, _, ok := strings.Cut(r.Feed, ".")
	switch {
	case !ok || major == "":
		return fmt.Sprintf("feed %q is not MAJOR.MINOR", r.Feed)
	case major != strings.SplitN(Version, ".", 2)[0]:
		return fmt.Sprintf("feed major version %s is not one this reader knows", major)
	case !ValidRunID(r.Run):
		return fmt.Sprintf("run %q is not a run id", r.Run)
	case !ValidApp(r.App):
		return fmt.Sprintf("app %q is outside [A-Za-z0-9_.+-]{1,32}", r.App)
	case r.PID <= 0:
		return "pid is missing"
	case r.Parent != "" && !ValidRunID(r.Parent):
		return fmt.Sprintf("parent %q is not a run id", r.Parent)
	case !textOK(r.Title, MaxTitle, false) || !textOK(r.Version, MaxVersion, false):
		return "title or version is not one line within its limit"
	}
	for k, v := range r.Origin {
		if !textOK(v, MaxOrigin, false) {
			return fmt.Sprintf("origin %s is not one line within its limit", k)
		}
	}
	f.Run = r
	return ""
}

// clear removes the record id and every record beneath it, with their links
// and actions; the empty id clears them all.
func (f *Feed) clear(id string, records map[string]Record) {
	under := func(x string) bool { return id == "" || x == id || strings.HasPrefix(x, id+"/") }
	for k := range records {
		if under(k) {
			delete(records, k)
		}
	}
	links := f.Links[:0]
	for _, l := range f.Links {
		if !under(l.ID) {
			links = append(links, l)
		}
	}
	f.Links = links
	actions := f.Actions[:0]
	for _, a := range f.Actions {
		if !under(a.ID) {
			actions = append(actions, a)
		}
	}
	f.Actions = actions
}

// strict decodes line into v, refusing a value of the wrong JSON type.
// Unknown keys are allowed, as SPEC.md asks.
func strict(line []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(line))
	if err := dec.Decode(v); err != nil {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) && te.Field != "" {
			return fmt.Errorf("%s has the wrong JSON type, want %s", te.Field, te.Type)
		}
		return errors.New("not a JSON object")
	}
	return nil
}

// Condition is whether a run ended, is running, or stopped without a report.
type Condition string

const (
	Ended   Condition = "ended"
	Running Condition = "running"
	Lost    Condition = "lost"
)

// Condition says how the run stands. alive reports whether a process with
// pid runs and started no later than since; a host checks the start time so
// a reused pid does not count.
func (f *Feed) Condition(alive func(pid int, since time.Time) bool) Condition {
	if f.End != nil {
		return Ended
	}
	since, _ := time.Parse(time.RFC3339Nano, f.Run.T)
	if alive(f.Run.PID, since) {
		return Running
	}
	return Lost
}

// Live is the records a host shows as current: all of them while the run is
// running; once it ended or was lost, only done and error records, as a
// terminal drops working and blocked records when a program exits.
func (f *Feed) Live(c Condition) []Record {
	if c == Running {
		return f.Records
	}
	out := []Record{}
	for _, r := range f.Records {
		if r.State == Done || r.State == Error {
			out = append(out, r)
		}
	}
	return out
}

// Blocked is the actions whose record is blocked: the ones a host shows.
func (f *Feed) Blocked(c Condition) []Action {
	out := []Action{}
	if c != Running {
		return out
	}
	state := map[string]State{}
	for _, r := range f.Records {
		state[r.ID] = r.State
	}
	for _, a := range f.Actions {
		if state[a.ID] == Blocked {
			out = append(out, a)
		}
	}
	return out
}
