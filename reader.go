package statusfeed

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// ErrNotFeed means a file's first line is not a run line this package can
// read; SPEC.md has a host ignore such a file.
var ErrNotFeed = errors.New("statusfeed: not a status feed")

// ErrRefused means ReadFile would not open a path SPEC.md has hosts ignore:
// a symbolic link, something other than a regular file, or (on Unix-like
// systems) a file another user owns.
var ErrRefused = errors.New("statusfeed: refused to open")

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
	// Truncated is set when the reader stopped short of the file: it passed
	// MaxFileBytes, or held as many records, links, actions, notes or
	// ignored lines as it keeps.
	Truncated bool `json:"truncated,omitempty"`

	// last is the latest t among the lines the reader kept.
	last time.Time
}

// Open opens a feed file the way SPEC.md asks a host to: without following a
// symbolic link, without blocking, and only when it is a regular file (on
// Unix-like systems, one its user owns). A refusal wraps ErrRefused.
func Open(path string) (*os.File, error) { return openNoFollow(path) }

// ReadFile reads the feed at path: a file Open accepts, whose run id is its
// name without ".jsonl".
func ReadFile(path string) (*Feed, error) {
	f, err := openNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	feed, err := Read(f)
	if err != nil {
		return nil, err
	}
	if name := strings.TrimSuffix(filepath.Base(path), ".jsonl"); feed.Run.Run != name {
		return nil, fmt.Errorf("%w: run %q does not match the file name", ErrNotFeed, feed.Run.Run)
	}
	return feed, nil
}

// Read derives a feed's state from its lines. It returns ErrNotFeed (wrapped
// with the reason) when the first line is not a valid run line of a known
// major version; every later line that breaks a rule is listed in Ignored.
func Read(r io.Reader) (*Feed, error) {
	// The buffer holds one line at its limit, so a file without line feeds
	// never makes the reader hold more than MaxLine bytes of it.
	limited := &io.LimitedReader{R: r, N: MaxFileBytes + 1}
	br := bufio.NewReaderSize(limited, MaxLine)
	feed := &Feed{Records: []Record{}, Links: []Link{}, Actions: []Action{}, Notes: []Note{}, Ignored: []Problem{}}
	records := map[string]Record{}
	n := 0
	note := func(reason string) error {
		if n == 1 && reason != "" {
			return fmt.Errorf("%w: line 1: %s", ErrNotFeed, reason)
		}
		if reason != "" {
			if len(feed.Ignored) == MaxIgnored {
				feed.Truncated = true
				return nil
			}
			feed.Ignored = append(feed.Ignored, Problem{Line: n, Reason: reason})
		}
		return nil
	}
	for {
		line, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// A line over the limit: skip through its line feed.
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = br.ReadSlice('\n')
			}
			if err == io.EOF {
				feed.Partial = true
				break
			}
			if err != nil {
				return nil, err
			}
			n++
			if err := note(fmt.Sprintf("over %d bytes", MaxLine)); err != nil {
				return nil, err
			}
			continue
		}
		if len(line) > 0 && line[len(line)-1] != '\n' {
			feed.Partial = true
			break
		}
		if len(line) > 0 {
			n++
			if err := note(feed.apply(n, line, records)); err != nil {
				return nil, err
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if limited.N <= 0 {
		feed.Truncated = true
		feed.Partial = false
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
func (f *Feed) apply(n int, line []byte, records map[string]Record) (reason string) {
	if len(line) > MaxLine {
		return fmt.Sprintf("over %d bytes", MaxLine)
	}
	if key, dup := duplicateKey(line); dup {
		return fmt.Sprintf("key %q appears twice", key)
	}
	var head struct {
		Type *string `json:"type"`
		T    *string `json:"t"`
	}
	if err := strict(line, &head); err != nil {
		return err.Error()
	}
	if head.Type == nil || head.T == nil || *head.Type == "" || *head.T == "" {
		return "no type or no t"
	}
	t, err := time.Parse(time.RFC3339Nano, *head.T)
	if err != nil {
		return fmt.Sprintf("t %q is not an RFC 3339 time", *head.T)
	}
	defer func() {
		// Only a line the reader kept says the run was alive then.
		if reason == "" && t.After(f.last) {
			f.last = t
		}
	}()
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
		if r.State == Clear {
			f.clear(r.ID, records)
			return ""
		}
		if _, known := records[r.ID]; !known && len(records) == MaxRecords {
			f.Truncated = true
			return ""
		}
		records[r.ID] = r
	case "link":
		var l Link
		if err := strict(line, &l); err != nil {
			return err.Error()
		}
		if err := checkLink(l); err != nil {
			return err.Error()
		}
		for i, old := range f.Links {
			if old.ID == l.ID && ((l.Rel != "" && old.Rel == l.Rel) || (l.Rel == "" && old.Rel == "" && old.Label == l.Label)) {
				f.Links[i] = l
				return ""
			}
		}
		if len(f.Links) == MaxLinks {
			f.Truncated = true
			return ""
		}
		f.Links = append(f.Links, l)
	case "action":
		var a Action
		if err := strict(line, &a); err != nil {
			return err.Error()
		}
		if err := checkAction(a); err != nil {
			return err.Error()
		}
		for i, old := range f.Actions {
			if old.ID == a.ID {
				f.Actions[i] = a
				return ""
			}
		}
		if len(f.Actions) == MaxActions {
			f.Truncated = true
			return ""
		}
		f.Actions = append(f.Actions, a)
	case "note":
		var nt Note
		if err := strict(line, &nt); err != nil {
			return err.Error()
		}
		if err := checkNote(nt); err != nil {
			return err.Error()
		}
		if nt.Line == 0 && present(line, "line") {
			return "line is below 1"
		}
		if len(f.Notes) == MaxNotes {
			f.Truncated = true
			return ""
		}
		f.Notes = append(f.Notes, nt)
	case "end":
		var e End
		if err := strict(line, &e); err != nil {
			return err.Error()
		}
		if !present(line, "exit") {
			return "end has no exit"
		}
		if err := checkEnd(e); err != nil {
			return err.Error()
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
	if err := checkRun(r); err != nil {
		return err.Error()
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

// present reports whether line's object has key with a value other than
// null: SPEC.md counts null, like an empty string, as absent.
func present(line []byte, key string) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(line, &fields) != nil {
		return false
	}
	v, ok := fields[key]
	return ok && string(bytes.TrimSpace(v)) != "null"
}

// duplicateKey reports the first key that appears twice in one object
// anywhere in data; SPEC.md has a reader ignore such a line rather than
// pick one of the values.
func duplicateKey(data []byte) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(data))
	var walk func() (string, bool, error)
	walk = func() (string, bool, error) {
		tok, err := dec.Token()
		if err != nil {
			return "", false, err
		}
		switch tok {
		case json.Delim('{'):
			seen := map[string]bool{}
			for dec.More() {
				k, err := dec.Token()
				if err != nil {
					return "", false, err
				}
				key, _ := k.(string)
				if seen[key] {
					return key, true, nil
				}
				seen[key] = true
				if key, dup, err := walk(); dup || err != nil {
					return key, dup, err
				}
			}
			_, err = dec.Token()
			return "", false, err
		case json.Delim('['):
			for dec.More() {
				if key, dup, err := walk(); dup || err != nil {
					return key, dup, err
				}
			}
			_, err = dec.Token()
			return "", false, err
		}
		return "", false, nil
	}
	key, dup, _ := walk()
	return key, dup
}

// strict decodes line into v, refusing a value of the wrong JSON type.
// Unknown keys are allowed, as SPEC.md asks.
func strict(line []byte, v any) error {
	if !utf8.Valid(line) {
		return errors.New("not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	if err := dec.Decode(v); err != nil {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) && te.Field != "" {
			return fmt.Errorf("%q has the wrong JSON type, want %s", te.Field, te.Type)
		}
		return errors.New("not a JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("text after the JSON object")
	}
	return nil
}

// Condition is whether a run ended, is running, or stopped without a report.
type Condition string

const (
	Ended   Condition = "ended"
	Running Condition = "running"
	Lost    Condition = "lost"
	// Unknown is a run with no end written where its pid means another
	// process: another boot session or pid namespace (a container, a VM,
	// WSL). A host shows it as running, marked unverified, until WaitingLimit
	// after its last line, when it reads as Lost.
	Unknown Condition = "unknown"
)

// futureSlack is how far ahead of the reader's clock a writer's clock may run
// before its times are not trusted.
const futureSlack = time.Hour

// Condition says how the run stands for h, usually ThisHost(time.Now()). A
// run written in h's boot session and pid namespace is Running while h.Alive
// finds its process, which checks the start time so a reused pid does not
// count. One written elsewhere is Unknown rather than checked against the
// wrong process, and Lost once WaitingLimit has passed since its last kept
// line, or at once when that line is dated more than an hour ahead of h.Now,
// since nothing here can tell it is still running.
func (f *Feed) Condition(h Here) Condition {
	if f.End != nil {
		return Ended
	}
	now := h.now()
	if !h.sameHost(f.Run) {
		// A last line dated well ahead of now cannot be trusted to bound the
		// run, so it cannot keep the run unknown either.
		if f.last.After(now.Add(futureSlack)) || now.Sub(f.last) > WaitingLimit {
			return Lost
		}
		return Unknown
	}
	since, _ := time.Parse(time.RFC3339Nano, f.Run.T)
	// A run line dated well ahead of now would let any older process with
	// its pid pass the start-time check, so it cannot be running.
	if since.After(now.Add(futureSlack)) {
		return Lost
	}
	alive := h.Alive
	if alive == nil {
		alive = Alive
	}
	if alive(f.Run.PID, since) {
		return Running
	}
	return Lost
}

// Live is the records a host shows as current: all of them while the run is
// running or its liveness is unknown; once it ended or was lost, only done
// and error records, as a terminal drops working and blocked records when a
// program exits, plus blocked records while a blocked end is Waiting.
func (f *Feed) Live(c Condition, h Here) []Record {
	if c == Running || c == Unknown {
		return f.Records
	}
	waiting := f.Waiting(h)
	out := []Record{}
	for _, r := range f.Records {
		if r.State == Done || r.State == Error || (r.State == Blocked && waiting) {
			out = append(out, r)
		}
	}
	return out
}

// Waiting reports whether the run ended blocked and its wait is still live
// at h.Now: the program exited while the work it ran waits on a person, so its
// blocked records stay live until the end's expires, and never past
// WaitingLimit after the end, whatever expires says. An end dated more than
// an hour ahead of now keeps no wait live.
func (f *Feed) Waiting(h Here) bool {
	now := h.now()
	if f.End == nil || f.End.State != Blocked {
		return false
	}
	ended, err := time.Parse(time.RFC3339Nano, f.End.T)
	// An end dated well ahead of now cannot bound the wait, so it does not
	// keep one live.
	if err != nil || ended.After(now.Add(futureSlack)) {
		return false
	}
	until := ended.Add(WaitingLimit)
	if e, err := time.Parse(time.RFC3339Nano, f.End.Expires); err == nil && e.Before(until) {
		until = e
	}
	return now.Before(until)
}

// LiveActions is the actions a host shows: those whose record is blocked,
// while the run is running or its liveness unknown, or while a blocked end
// is Waiting.
func (f *Feed) LiveActions(c Condition, h Here) []Action {
	out := []Action{}
	if c != Running && c != Unknown && !f.Waiting(h) {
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
