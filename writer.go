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
	// NoParentEnv keeps Start from setting STATUS_FEED_PARENT in this
	// process's environment. Set it when the program builds its children's
	// environment itself; ChildEnv then gives the variable to add.
	NoParentEnv bool

	// Getenv and Now replace os.Getenv and time.Now, for tests.
	Getenv func(string) string
	Now    func() time.Time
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
}

// Start begins a run. It opens the run's file when STATUS_FEED_DIR names a
// directory, and otherwise writes no feed. It returns an error only for
// options no run may have.
func Start(o Options) (*Run, error) {
	if !ValidApp(o.App) {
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
	r := &Run{app: o.App, term: o.Terminal, now: now}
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
		Version: Clean(o.Version, MaxVersion),
		Title:   Clean(o.Title, MaxTitle),
		PID:     os.Getpid(),
		T:       stamp(start),
	}
	if p := getenv(EnvParent); ValidRunID(p) {
		info.Parent = p
	}
	for _, k := range OriginVars {
		if v := getenv(k); v != "" {
			if info.Origin == nil {
				info.Origin = map[string]string{}
			}
			info.Origin[k] = Clean(v, MaxOrigin)
		}
	}
	r.mu.Lock()
	r.write("run", info)
	r.mu.Unlock()
	if r.f != nil && !o.NoParentEnv {
		os.Setenv(EnvParent, r.id)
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

// Err is the error that ended the feed early, if one did.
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
// removes it and every record beneath it. Text is cleaned to fit.
func (r *Run) Status(rec Record) error {
	if rec.State != Clear {
		rec.Title = Clean(rec.Title, MaxTitle)
		rec.Msg = Clean(rec.Msg, MaxMsg)
		rec.Unit = Clean(rec.Unit, MaxUnit)
	}
	if err := checkRecord(rec); err != nil {
		return fmt.Errorf("statusfeed: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		return nil
	}
	rec.T = stamp(r.now())
	r.write("status", rec)
	if rec.ID == "" && rec.State != Clear {
		progress := rec.Progress
		if progress == nil && rec.Done != nil {
			progress = Percent(*rec.Done, *rec.Total)
		}
		r.report(osc7501.Report{State: osc7501.State(rec.State), Kind: osc7501.Kind(rec.Kind), Progress: progress, Title: rec.Title, Msg: rec.Msg})
	}
	return nil
}

// Link records a place to look, for the record l.ID or the whole run.
func (r *Run) Link(l Link) error {
	l.Label = Clean(l.Label, MaxTitle)
	switch {
	case !ValidID(l.ID):
		return fmt.Errorf("statusfeed: id %q is not a record id", l.ID)
	case l.Rel != "" && !relToken.MatchString(l.Rel):
		return fmt.Errorf("statusfeed: rel %q is outside [a-z0-9_-]{1,32}", l.Rel)
	case l.Label == "":
		return errors.New("statusfeed: a link needs a label")
	case !ValidURL(l.URL):
		return fmt.Errorf("statusfeed: %q is not an absolute http or https URL", l.URL)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ended {
		l.T = stamp(r.now())
		r.write("link", l)
	}
	return nil
}

// Action records what would unblock the record a.ID. Its command must be one
// line the user can run exactly as shown.
func (r *Run) Action(a Action) error {
	a.Label = Clean(a.Label, MaxTitle)
	switch {
	case !ValidID(a.ID):
		return fmt.Errorf("statusfeed: id %q is not a record id", a.ID)
	case a.Label == "":
		return errors.New("statusfeed: an action needs a label")
	case a.Command == "" && a.URL == "":
		return errors.New("statusfeed: an action needs a command or a URL")
	case a.Command != "" && !textOK(a.Command, MaxCommand, false):
		return fmt.Errorf("statusfeed: a command is one line of at most %d bytes", MaxCommand)
	case a.URL != "" && !ValidURL(a.URL):
		return fmt.Errorf("statusfeed: %q is not an absolute http or https URL", a.URL)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ended {
		a.T = stamp(r.now())
		r.write("action", a)
	}
	return nil
}

// Note records a milestone or a diagnostic.
func (r *Run) Note(n Note) error {
	n.Msg = Clean(n.Msg, MaxMsg)
	n.Detail = CleanDetail(n.Detail, MaxDetail)
	n.File = Clean(n.File, MaxFile)
	switch {
	case !ValidID(n.ID):
		return fmt.Errorf("statusfeed: id %q is not a record id", n.ID)
	case checkLevel(n.Level) != nil:
		return fmt.Errorf("statusfeed: %w", checkLevel(n.Level))
	case n.Msg == "":
		return errors.New("statusfeed: a note needs a message")
	case n.Line < 0:
		return errors.New("statusfeed: a line number starts at 1")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ended {
		n.T = stamp(r.now())
		r.write("note", n)
	}
	return nil
}

// End writes the run's last line and closes its file. Call it just before
// the program exits: State Done when it did what it was asked, Error when it
// failed, Idle when it was interrupted. Later calls do nothing.
func (r *Run) End(e End) error {
	e.Msg = Clean(e.Msg, MaxMsg)
	if err := checkEndState(e.State); err != nil {
		return fmt.Errorf("statusfeed: %w", err)
	}
	if e.Msg == "" {
		return errors.New("statusfeed: an end needs a message")
	}
	if err := checkOutcome(e.Outcome); err != nil {
		return fmt.Errorf("statusfeed: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		return nil
	}
	r.ended = true
	e.T = stamp(r.now())
	r.write("end", e)
	r.report(osc7501.Report{State: osc7501.State(e.State), Msg: e.Msg})
	if r.f != nil {
		r.f.Close()
		r.f = nil
	}
	return nil
}

// write appends one line; the caller holds mu. A failed write ends the feed.
func (r *Run) write(kind string, v any) {
	if r.f == nil {
		return
	}
	line, err := encode(kind, v)
	if err != nil {
		return
	}
	if _, err := r.f.Write(line); err != nil {
		r.err = err
		r.f.Close()
		r.f = nil
	}
}

// encode renders v as one line with its type, shrinking a note's detail or
// an end's outcome when escaping pushes the line past MaxLine.
func encode(kind string, v any) ([]byte, error) {
	for {
		line, err := marshalLine(kind, v)
		if err != nil || len(line) <= MaxLine {
			return line, err
		}
		switch x := v.(type) {
		case Note:
			if x.Detail == "" {
				return nil, errors.New("statusfeed: note too long")
			}
			x.Detail = cut(x.Detail, len(x.Detail)/2)
			v = x
		case End:
			if len(x.Outcome) == 0 {
				return nil, errors.New("statusfeed: end too long")
			}
			keys := make([]string, 0, len(x.Outcome))
			for k := range x.Outcome {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			o := make(map[string]any, len(keys)-1)
			for _, k := range keys[:len(keys)-1] {
				o[k] = x.Outcome[k]
			}
			x.Outcome = o
			v = x
		default:
			return nil, fmt.Errorf("statusfeed: %s line over %d bytes", kind, MaxLine)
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

func newRunID(t time.Time, app string) string {
	var b [3]byte
	rand.Read(b[:])
	safe := strings.Map(func(r rune) rune {
		if r == '+' {
			return '_'
		}
		return r
	}, app)
	return fmt.Sprintf("%s-%s-%d-%s", t.UTC().Format("20060102T150405Z"), safe, os.Getpid(), hex.EncodeToString(b[:]))
}
