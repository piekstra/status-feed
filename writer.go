package statusfeed

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/piekstra/status-feed/osc7501"
)

// Options describe a run.
type Options struct {
	// App is the program as installed, such as "terraform". Required.
	App     string
	Version string
	// Title says what this run does, for a person.
	Title string
	// Terminal, when set, also receives OSC 7501 reports for the root record
	// and the end. The caller decides when it qualifies: typically standard
	// error when it is a terminal, TERM is not "dumb", and the command is not
	// printing machine-readable output.
	Terminal io.Writer
	// ExportParent sets STATUS_FEED_PARENT to this run in the process's own
	// environment once the feed opens, so every child started afterwards
	// inherits it and a host shows that child's run under this one; End puts
	// the variable back. It changes process-wide state, so prefer ChildEnv,
	// and do not use it while other goroutines start processes or read the
	// environment for another purpose.
	ExportParent bool

	// Getenv, Now and AfterFunc replace os.Getenv, time.Now and the timer
	// that writes held reports, for tests. AfterFunc runs f after d and
	// returns a function that stops it.
	Getenv    func(string) string
	Now       func() time.Time
	AfterFunc func(d time.Duration, f func()) (stop func() bool)
}

// Run is one run's feed. Its methods are safe for concurrent use. A run with
// no feed (STATUS_FEED_DIR unset, or a write failed) still checks its input
// and still writes to the terminal.
type Run struct {
	mu    sync.Mutex
	f     *os.File
	id    string
	app   string
	term  io.Writer
	now   func() time.Time
	ended bool
	err   error
	// restore puts STATUS_FEED_PARENT back as it was before ExportParent.
	restore func()
	// written is the file's size; last is each record's last written report
	// and when, and pending the latest report held back by the once-a-second
	// rule, for the budgets in SPEC.md.
	written int64
	last    map[string]Record
	lastAt  map[string]time.Time
	pending map[string]Record
	// links and actions hold the record id of each link key and action
	// written, and notes counts notes, to keep to what a reader keeps.
	links   map[string]string
	actions map[string]bool
	notes   int
	// stopFlush stops the timer that writes held reports a second after
	// they were held, so one is never left waiting on a call that does not
	// come; nil while none runs.
	stopFlush func() bool
	afterFunc func(time.Duration, func()) func() bool
}

// Start begins a run. It opens the run's file when STATUS_FEED_DIR names a
// directory, and otherwise writes no feed. It returns an error only for
// options no run may have.
func Start(o Options) (*Run, error) {
	if !validApp(o.App) {
		return nil, fmt.Errorf("statusfeed: app %q is outside [A-Za-z0-9_.+-]{1,32}", o.App)
	}
	getenv := o.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	afterFunc := o.AfterFunc
	if afterFunc == nil {
		afterFunc = func(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop }
	}
	r := &Run{app: o.App, term: o.Terminal, now: now, last: map[string]Record{}, lastAt: map[string]time.Time{},
		pending: map[string]Record{}, links: map[string]string{}, actions: map[string]bool{}, afterFunc: afterFunc}
	dir := getenv(EnvDir)
	if dir == "" || !filepath.IsAbs(dir) {
		return r, nil
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return r, nil
	}
	start := now()
	for range 3 {
		id := newRunID(start, o.App)
		f, err := os.OpenFile(filepath.Join(dir, id+".jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_APPEND, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			r.err = err
			return r, nil
		}
		r.f, r.id = f, id
		break
	}
	if r.f == nil {
		return r, nil
	}
	info := RunInfo{
		Feed:    Version,
		Run:     r.id,
		App:     o.App,
		Version: clean(o.Version, MaxVersion),
		Title:   clean(o.Title, MaxTitle),
		PID:     os.Getpid(),
		T:       stamp(start),
	}
	info.Boot, info.PIDNS = hostIdentity()
	if p := getenv(EnvParent); ValidRunID(p) {
		info.Parent = p
	}
	for _, k := range originVars {
		if v := getenv(k); v != "" {
			if info.Origin == nil {
				info.Origin = map[string]string{}
			}
			info.Origin[k] = clean(v, MaxOrigin)
		}
	}
	r.mu.Lock()
	r.write("run", info)
	r.mu.Unlock()
	if r.f != nil && o.ExportParent {
		prev, had := os.LookupEnv(EnvParent)
		if os.Setenv(EnvParent, r.id) == nil {
			id := r.id
			r.restore = func() {
				if os.Getenv(EnvParent) != id {
					return // something else set it since
				}
				if had {
					os.Setenv(EnvParent, prev)
				} else {
					os.Unsetenv(EnvParent)
				}
			}
		}
	}
	return r, nil
}

// ID is the run id, or "" when the run writes no feed.
func (r *Run) ID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return ""
	}
	return r.id
}

// Enabled reports whether the run is writing a feed.
func (r *Run) Enabled() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.f != nil
}

// Err is the last error writing the feed: one that ended it (a failed
// write), or a line it skipped (one that could not be kept under MaxLine).
func (r *Run) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

// ChildEnv is env with STATUS_FEED_PARENT set to this run, for a child
// process the program starts with an environment of its own making.
func (r *Run) ChildEnv(env []string) []string {
	id := r.ID()
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, EnvParent+"=") {
			out = append(out, kv)
		}
	}
	if id != "" {
		out = append(out, EnvParent+"="+id)
	}
	return out
}

// Status reports a record. It replaces the record with the same ID; Clear
// removes it and every record beneath it. Text is cleaned to fit. A report
// that keeps the record's state and kind is written at most once a
// ProgressEvery: the latest one waits and goes in when its second is up,
// written by a timer if no other call comes, and before the end line. Past WriterBudget only changes of state or
// kind are written.
func (r *Run) Status(rec Record) error {
	if rec.State != Clear {
		rec.Title = clean(rec.Title, MaxTitle)
		rec.Msg = clean(rec.Msg, MaxMsg)
		rec.Unit = clean(rec.Unit, MaxUnit)
	}
	if err := checkRecord(rec); err != nil {
		return fmt.Errorf("statusfeed: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		return nil
	}
	at := r.now()
	r.flushDue(at)
	if rec.State == Clear {
		r.forget(rec.ID)
	} else if r.hold(rec, at) {
		return nil
	} else if _, known := r.last[rec.ID]; !known && len(r.last) >= MaxRecords {
		return r.overCount("status", "records", MaxRecords)
	}
	return r.writeStatus(rec, at)
}

// overCount records and returns a skip for a line past what a reader keeps:
// MaxRecords records at once, MaxLinks links, MaxActions actions, MaxNotes
// notes. The caller holds mu.
func (r *Run) overCount(kind, limit string, n int) error {
	skip := &TruncatedError{Kind: kind, Skipped: true, Limit: limit, LimitN: n}
	r.err = skip
	return skip
}

// writeStatus writes rec and mirrors the root record to the terminal; the
// caller holds mu.
func (r *Run) writeStatus(rec Record, at time.Time) error {
	rec.T = stamp(at)
	err := r.write("status", rec)
	if rec.State != Clear {
		r.last[rec.ID], r.lastAt[rec.ID] = rec, at
		delete(r.pending, rec.ID)
	}
	if rec.ID == "" && rec.State != Clear {
		progress := rec.Progress
		if progress == nil && rec.Done != nil {
			progress = Percent(*rec.Done, *rec.Total)
		}
		r.report(osc7501.Report{State: osc7501.State(rec.State), Kind: osc7501.Kind(rec.Kind), Progress: progress, Title: rec.Title, Msg: rec.Msg})
	}
	return err
}

// hold reports whether rec waits instead of being written now. A report that
// keeps its record's state and kind goes in at most once a ProgressEvery,
// the latest one held until then; past WriterBudget it is dropped. A new
// record or a change of state or kind is written at once. The caller holds
// mu.
func (r *Run) hold(rec Record, at time.Time) bool {
	prev, ok := r.last[rec.ID]
	if !ok || prev.State != rec.State || prev.Kind != rec.Kind {
		return false
	}
	if r.written > WriterBudget {
		delete(r.pending, rec.ID)
		return true
	}
	if at.Sub(r.lastAt[rec.ID]) < ProgressEvery {
		r.pending[rec.ID] = rec
		r.armFlush(at)
		return true
	}
	return false
}

// armFlush starts the timer that writes held reports when the earliest is
// due, if it is not running; the caller holds mu.
func (r *Run) armFlush(at time.Time) {
	if r.stopFlush != nil || len(r.pending) == 0 {
		return
	}
	due := ProgressEvery
	for id := range r.pending {
		if d := r.lastAt[id].Add(ProgressEvery).Sub(at); d < due {
			due = d
		}
	}
	r.stopFlush = r.afterFunc(max(due, time.Millisecond), func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.stopFlush = nil
		if r.ended {
			return
		}
		now := r.now()
		r.flushDue(now)
		// Rearm only for reports still held, by the run's own clock.
		r.armFlush(now)
	})
}

// flushDue writes held reports whose wait is over; the caller holds mu.
func (r *Run) flushDue(at time.Time) {
	for _, id := range r.pendingIDs() {
		if at.Sub(r.lastAt[id]) >= ProgressEvery {
			r.writeStatus(r.pending[id], at)
		}
	}
}

// flushAll writes every held report, before the end line; the caller holds
// mu.
func (r *Run) flushAll(at time.Time) {
	for _, id := range r.pendingIDs() {
		r.writeStatus(r.pending[id], at)
	}
}

func (r *Run) pendingIDs() []string {
	ids := make([]string, 0, len(r.pending))
	for id := range r.pending {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// forget drops what the throttle remembers of id and every record beneath
// it, as a clear removes them for a reader; the caller holds mu.
func (r *Run) forget(id string) {
	under := func(k string) bool { return id == "" || k == id || strings.HasPrefix(k, id+"/") }
	for _, m := range []map[string]Record{r.last, r.pending} {
		for k := range m {
			if under(k) {
				delete(m, k)
				delete(r.lastAt, k)
			}
		}
	}
	for k, owner := range r.links {
		if under(owner) {
			delete(r.links, k)
		}
	}
	for k := range r.actions {
		if under(k) {
			delete(r.actions, k)
		}
	}
}

// Link records a place to look, for the record l.ID or the whole run. Past
// WriterBudget it is skipped, with a *TruncatedError saying so.
func (r *Run) Link(l Link) error {
	l.Label = clean(l.Label, MaxTitle)
	if err := checkLink(l); err != nil {
		return fmt.Errorf("statusfeed: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		return nil
	}
	at := r.now()
	r.flushDue(at)
	key := l.ID + "\x00" + l.Rel
	if l.Rel == "" {
		key = l.ID + "\x00\x00" + l.Label
	}
	if _, known := r.links[key]; !known && len(r.links) >= MaxLinks {
		return r.overCount("link", "links", MaxLinks)
	}
	l.T = stamp(at)
	err := r.write("link", l)
	r.links[key] = l.ID
	return err
}

// Action records what would unblock the record a.ID. Its command must be one
// line the user can run exactly as shown.
func (r *Run) Action(a Action) error {
	a.Label = clean(a.Label, MaxTitle)
	if err := checkAction(a); err != nil {
		return fmt.Errorf("statusfeed: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		return nil
	}
	at := r.now()
	r.flushDue(at)
	if !r.actions[a.ID] && len(r.actions) >= MaxActions {
		return r.overCount("action", "actions", MaxActions)
	}
	a.T = stamp(at)
	err := r.write("action", a)
	r.actions[a.ID] = true
	return err
}

// Note records a milestone or a diagnostic. Past WriterBudget it is
// skipped, with a *TruncatedError saying so.
func (r *Run) Note(n Note) error {
	n.Msg = clean(n.Msg, MaxMsg)
	n.Detail = cleanDetail(n.Detail, MaxDetail)
	n.File = clean(n.File, MaxFile)
	if err := checkNote(n); err != nil {
		return fmt.Errorf("statusfeed: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		return nil
	}
	at := r.now()
	r.flushDue(at)
	if r.notes >= MaxNotes {
		return r.overCount("note", "notes", MaxNotes)
	}
	n.T = stamp(at)
	r.notes++
	return r.write("note", n)
}

// End writes the run's last line and closes its file. Call it just before
// the program exits: State Done when it did what it was asked, Error when it
// failed, Idle when it was interrupted, and Blocked with a Kind when it exits
// while the work it started waits on a person (an approval), so a host keeps
// showing that record's action until Expires, or a time the host chooses. An
// error from checking e means nothing was written and the run is still open;
// a *TruncatedError means the run ended with some outcome keys left out.
// Later calls do nothing.
func (r *Run) End(e End) error {
	e.Msg = clean(e.Msg, MaxMsg)
	if err := checkEnd(e); err != nil {
		return fmt.Errorf("statusfeed: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		return nil
	}
	r.ended = true
	if r.stopFlush != nil {
		r.stopFlush()
		r.stopFlush = nil
	}
	at := r.now()
	r.flushAll(at)
	e.T = stamp(at)
	cutErr := r.write("end", e)
	r.report(osc7501.Report{State: osc7501.State(e.State), Kind: osc7501.Kind(e.Kind), Msg: e.Msg})
	if r.f != nil {
		r.f.Close()
		r.f = nil
	}
	if r.restore != nil {
		r.restore()
	}
	return cutErr
}

// TruncatedError says a line did not fit MaxLine once JSON escaping was
// applied. Unless Skipped, it was written shorter: a note's detail was cut,
// or an end's outcome lost the keys in Dropped, and an End that returns it
// has ended the run. A Skipped line was not written; the feed stays open.
// Every method that writes a line returns it, and Err keeps the last one.
type TruncatedError struct {
	Kind    string   // the line's type
	Dropped []string // outcome keys left out of an end
	Skipped bool
	// Budget says the line was skipped because the file is past
	// WriterBudget, not because the line itself is too long.
	Budget bool
	// Limit names the count the run already holds the most of (records,
	// links, actions or notes), LimitN being that most, when the line was
	// skipped to keep to what a reader keeps.
	Limit  string
	LimitN int
}

func (e *TruncatedError) Error() string {
	switch {
	case e.Limit != "":
		return fmt.Sprintf("statusfeed: a run keeps at most %d %s; %s line skipped", e.LimitN, e.Limit, e.Kind)
	case e.Budget:
		return fmt.Sprintf("statusfeed: the feed is past its %d-byte budget; %s line skipped", WriterBudget, e.Kind)
	case e.Skipped:
		return fmt.Sprintf("statusfeed: %s line over %d bytes; skipped", e.Kind, MaxLine)
	case len(e.Dropped) > 0:
		return fmt.Sprintf("statusfeed: end line over %d bytes; dropped outcome keys %s", MaxLine, strings.Join(e.Dropped, ", "))
	}
	return fmt.Sprintf("statusfeed: %s line over %d bytes; shortened it", e.Kind, MaxLine)
}

// write appends one line; the caller holds mu. A failed write ends the feed
// quietly. A line that had to be shortened, or skipped, to fit MaxLine stays
// out of the way too, but is recorded in Err and returned, so End can tell
// its caller which outcome keys a host will not see.
func (r *Run) write(kind string, v any) error {
	if r.f == nil {
		return nil
	}
	line, cutErr := encode(kind, v)
	if cutErr != nil {
		r.err = cutErr
	}
	if line == nil {
		return cutErr
	}
	// Past the budget only what a host needs to show the run's state goes
	// in, and the last MaxLine bytes stay free for the end line.
	if kind != "end" && (r.written+int64(len(line)) > MaxFileBytes-MaxLine || (r.written > WriterBudget && (kind == "note" || kind == "link"))) {
		skip := &TruncatedError{Kind: kind, Skipped: true, Budget: true}
		r.err = skip
		return skip
	}
	r.written += int64(len(line))
	if _, err := r.f.Write(line); err != nil {
		r.err = err
		r.f.Close()
		r.f = nil
	}
	return cutErr
}

// encode renders v as one line with its type. When escaping pushes the line
// past MaxLine it halves a note's detail, or drops an end's outcome keys
// from the last in sorted order, and says so in the error beside the line it
// still returns. A line it cannot shorten comes back nil with an error.
func encode(kind string, v any) ([]byte, error) {
	var dropped []string
	shortened := false
	for {
		line, err := marshalLine(kind, v)
		if err != nil {
			return nil, err
		}
		if len(line) <= MaxLine {
			switch {
			case len(dropped) > 0:
				return line, &TruncatedError{Kind: "end", Dropped: dropped}
			case shortened:
				return line, &TruncatedError{Kind: "note"}
			}
			return line, nil
		}
		switch x := v.(type) {
		case Note:
			if x.Detail == "" {
				return nil, &TruncatedError{Kind: kind, Skipped: true}
			}
			x.Detail = cut(x.Detail, len(x.Detail)/2)
			shortened = true
			v = x
		case End:
			if len(x.Outcome) == 0 {
				return nil, &TruncatedError{Kind: kind, Skipped: true}
			}
			keys := make([]string, 0, len(x.Outcome))
			for k := range x.Outcome {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			last := keys[len(keys)-1]
			dropped = append([]string{last}, dropped...)
			o := make(map[string]any, len(keys)-1)
			for _, k := range keys[:len(keys)-1] {
				o[k] = x.Outcome[k]
			}
			x.Outcome = o
			v = x
		default:
			return nil, &TruncatedError{Kind: kind, Skipped: true}
		}
	}
}

func marshalLine(kind string, v any) ([]byte, error) {
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	// The type goes first so a person reading the file sees it at once.
	b := bytes.TrimSuffix(body.Bytes(), []byte("\n"))
	out := make([]byte, 0, len(b)+len(kind)+12)
	out = append(out, `{"type":"`...)
	out = append(out, kind...)
	out = append(out, '"')
	if len(b) > 2 {
		out = append(out, ',')
	}
	out = append(out, b[1:]...)
	return append(out, '\n'), nil
}

func (r *Run) report(rep osc7501.Report) {
	if r.term == nil {
		return
	}
	rep.App = r.app
	if seq, err := osc7501.Encode(rep); err == nil {
		io.WriteString(r.term, seq)
	}
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// newRunID is <time>-<app>-<pid>-<random>, with the app cut so the id keeps
// to the 64 characters a run id may have whatever the pid's length.
func newRunID(t time.Time, app string) string {
	return runIDFor(t, app, os.Getpid())
}

func runIDFor(t time.Time, app string, pid int) string {
	var b [3]byte
	rand.Read(b[:])
	safe := strings.Map(func(r rune) rune {
		if r == '+' {
			return '_'
		}
		return r
	}, app)
	rest := fmt.Sprintf("-%d-%s", pid, hex.EncodeToString(b[:]))
	head := t.UTC().Format("20060102T150405Z") + "-"
	if room := 64 - len(head) - len(rest); len(safe) > room {
		safe = safe[:max(room, 1)]
	}
	return head + safe + rest
}
