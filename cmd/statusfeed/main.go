// Command statusfeed shows and validates status feeds.
//
//	statusfeed show [--json] [file or directory]   (default: $STATUS_FEED_DIR)
//	statusfeed validate <file>...
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	statusfeed "github.com/piekstra/status-feed"
	"github.com/piekstra/status-feed/osc7501"
)

const usage = `statusfeed shows and validates status feeds (see SPEC.md).

Usage:
  statusfeed show [--json] [file or directory]
      The state of each run: its records, links, actions for blocked
      records, notes and end. With no path, the directory STATUS_FEED_DIR
      names. A child run is shown under its parent. In a directory, a file
      that is not a feed, or that cannot be read, is skipped with a line on
      stderr; a file named on its own that fails exits 1.
      --json prints {"schema": "statusfeed-show/1", "runs": [...]}, each
      run with its file, condition (running, ended, lost, or unknown for a
      run written in another boot session or pid namespace), whether a
      blocked end still waits, the actions a host shows, and its state.
  statusfeed validate <file>...
      Lists every line a reader would ignore as file:line: reason, and a
      file it cannot read, or whose last line has no line feed, as
      file: reason. Exits 1 when it lists anything. A host also ignores a
      file whose name is not its run id; validate does not check the name.

Exit codes: 0 done, 1 a failure the output describes, 2 a usage error.
`

// showSchema names the shape of show --json, so it can change without
// breaking whoever parses it.
const showSchema = "statusfeed-show/1"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, statusfeed.Alive, time.Now()))
}

// alive is the liveness check show uses: statusfeed.Alive, or a stand-in in
// tests.
type alive func(pid int, since time.Time) bool

func run(args []string, stdout, stderr io.Writer, isAlive alive, now time.Time) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(stdout, usage)
		return 0
	}
	switch args[0] {
	case "show":
		return show(args[1:], stdout, stderr, isAlive, now)
	case "validate":
		return validate(args[1:], stdout, stderr)
	}
	fmt.Fprintf(stderr, "statusfeed: unknown command %q\n\n%s", args[0], usage)
	return 2
}

type shown struct {
	file      string
	condition statusfeed.Condition
	feed      *statusfeed.Feed
	here      statusfeed.Here
}

// showRun is one run in show --json: this command's own shape, so a change
// to the library's types does not change it unnoticed.
type showRun struct {
	File      string               `json:"file"`
	Condition statusfeed.Condition `json:"condition"`
	Run       statusfeed.RunInfo   `json:"run"`
	Records   []statusfeed.Record  `json:"records"`
	Links     []statusfeed.Link    `json:"links"`
	Actions   []statusfeed.Action  `json:"actions"`
	Notes     []statusfeed.Note    `json:"notes"`
	End       *statusfeed.End      `json:"end"`
	// Waiting is whether a blocked end still waits on someone; LiveActions
	// is what a host shows now, so a consumer need not rebuild the rules.
	Waiting     bool                 `json:"waiting"`
	LiveActions []statusfeed.Action  `json:"live_actions"`
	Ignored     []statusfeed.Problem `json:"ignored"`
	Partial     bool                 `json:"partial"`
	Truncated   bool                 `json:"truncated"`
}

func show(args []string, stdout, stderr io.Writer, isAlive alive, now time.Time) int {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print each run's derived state as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 1 {
		fmt.Fprintf(stderr, "statusfeed: show takes one path, and flags before it; got %s\n", safe(strings.Join(fs.Args(), " ")))
		return 2
	}
	path := fs.Arg(0)
	if path == "" {
		path = os.Getenv(statusfeed.EnvDir)
	}
	if path == "" {
		fmt.Fprintln(stderr, "statusfeed: no path given and STATUS_FEED_DIR is not set")
		return 2
	}
	files, single, err := feedFiles(path)
	if err != nil {
		fmt.Fprintf(stderr, "statusfeed: %s: %s\n", safe(path), reason(err))
		return 1
	}
	var runs []shown
	for _, f := range files {
		feed, err := statusfeed.ReadFile(f)
		if err != nil {
			if single {
				fmt.Fprintf(stderr, "statusfeed: %s: %s\n", safe(f), reason(err))
				return 1
			}
			// One unreadable file never hides the others, and its name,
			// which whoever writes in the directory chose, is escaped.
			fmt.Fprintf(stderr, "statusfeed: skipping %s: %s\n", safe(f), reason(err))
			continue
		}
		here := statusfeed.ThisHost(now)
		here.Alive = isAlive
		runs = append(runs, shown{file: f, condition: feed.Condition(here), feed: feed, here: here})
	}
	if *asJSON {
		out := struct {
			Schema string    `json:"schema"`
			Runs   []showRun `json:"runs"`
		}{Schema: showSchema, Runs: []showRun{}}
		for _, r := range runs {
			f := r.feed
			out.Runs = append(out.Runs, showRun{
				File: r.file, Condition: r.condition, Run: f.Run, Records: f.Records, Links: f.Links,
				Actions: f.Actions, Notes: f.Notes, End: f.End, Waiting: f.Waiting(r.here), LiveActions: f.LiveActions(r.condition, r.here),
				Ignored: f.Ignored, Partial: f.Partial, Truncated: f.Truncated,
			})
		}
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			fmt.Fprintf(stderr, "statusfeed: %v\n", err)
			return 1
		}
		return 0
	}
	if len(runs) == 0 {
		fmt.Fprintln(stdout, "No runs.")
		return 0
	}
	// ReadFile ties each run id to its file name, so ids are unique here.
	byID := map[string]bool{}
	for _, r := range runs {
		byID[r.feed.Run.Run] = true
	}
	children := map[string][]shown{}
	var top []shown
	for _, r := range runs {
		if p := r.feed.Run.Parent; p != "" && p != r.feed.Run.Run && byID[p] {
			children[p] = append(children[p], r)
		} else {
			top = append(top, r)
		}
	}
	// A visited set stops parent loops; runs only a loop reaches are shown
	// at the top afterwards.
	seen := map[string]bool{}
	var walk func(r shown, depth int)
	walk = func(r shown, depth int) {
		if seen[r.feed.Run.Run] {
			return
		}
		seen[r.feed.Run.Run] = true
		render(stdout, r, strings.Repeat("    ", depth))
		for _, c := range children[r.feed.Run.Run] {
			walk(c, depth+1)
		}
	}
	first := true
	for _, group := range [][]shown{top, runs} {
		for _, r := range group {
			if seen[r.feed.Run.Run] {
				continue
			}
			if !first {
				fmt.Fprintln(stdout)
			}
			first = false
			walk(r, 0)
		}
	}
	return 0
}

func render(w io.Writer, r shown, pad string) {
	f := r.feed
	condition := string(r.condition)
	if r.condition == statusfeed.Unknown {
		condition = "unknown (not verifiable here)"
	}
	head := []string{f.Run.Run, strings.TrimSpace(f.Run.App + " " + f.Run.Version), condition}
	if f.Run.Title != "" {
		head = append(head, f.Run.Title)
	}
	fmt.Fprintf(w, "%s%s\n", pad, strings.Join(head, " | "))
	for _, rec := range f.Live(r.condition, r.here) {
		id := rec.ID
		if id == "" {
			id = "(root)"
		}
		state := string(rec.State)
		if rec.Kind != "" {
			state += " (" + string(rec.Kind) + ")"
		}
		switch {
		case rec.Progress != nil:
			state += fmt.Sprintf(" %d%%", *rec.Progress)
		case rec.Done != nil:
			state += fmt.Sprintf(" %d of %d %s", *rec.Done, *rec.Total, rec.Unit)
		}
		fmt.Fprintf(w, "%s  %s | %s | %s\n", pad, id, strings.TrimSpace(state), orDash(join(rec.Title, rec.Msg)))
	}
	for _, a := range f.LiveActions(r.condition, r.here) {
		target := a.Command
		if target == "" {
			target = a.URL
		}
		fmt.Fprintf(w, "%s  Action: %s: %s\n", pad, a.Label, target)
	}
	for _, l := range f.Links {
		fmt.Fprintf(w, "%s  Link: %s %s\n", pad, l.Label, l.URL)
	}
	for _, n := range f.Notes {
		fmt.Fprintf(w, "%s  Note (%s): %s\n", pad, n.Level, n.Msg)
	}
	switch {
	case f.End != nil:
		fmt.Fprintf(w, "%s  End: %s, exit %d: %s\n", pad, f.End.State, f.End.Exit, f.End.Msg)
	case r.condition == statusfeed.Lost:
		fmt.Fprintf(w, "%s  End: none; process %d is gone, so the run stopped without reporting\n", pad, f.Run.PID)
	}
	if f.Truncated {
		fmt.Fprintf(w, "%s  The file is larger than a reader keeps; later lines were not read.\n", pad)
	}
}

func join(title, msg string) string {
	switch {
	case title == "":
		return msg
	case msg == "":
		return title
	}
	return title + ": " + msg
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func validate(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "statusfeed: validate takes one or more files")
		return 2
	}
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			fmt.Fprintf(stderr, "statusfeed: validate takes files, not %s\n", safe(a))
			return 2
		}
	}
	bad := false
	for _, f := range args {
		feed, err := readLines(f)
		if err != nil {
			fmt.Fprintf(stdout, "%s: %s\n", safe(f), reason(err))
			bad = true
			continue
		}
		for _, p := range feed.Ignored {
			fmt.Fprintf(stdout, "%s:%d: %s\n", safe(f), p.Line, safe(p.Reason))
			bad = true
		}
		if feed.Partial {
			fmt.Fprintf(stdout, "%s: the last line has no line feed\n", safe(f))
			bad = true
		}
		if feed.Truncated {
			fmt.Fprintf(stdout, "%s: larger than a reader keeps; later lines were not checked\n", safe(f))
			bad = true
		}
	}
	if bad {
		return 1
	}
	return 0
}

// readLines checks a file's lines without the host's file-name rule, so a
// copy saved under another name can still be validated. It opens the file as
// a host does, so a FIFO or device named by a glob cannot block it.
func readLines(path string) (*statusfeed.Feed, error) {
	f, err := statusfeed.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return statusfeed.Read(f)
}

// feedFiles is path itself (single), or the .jsonl files directly in it,
// oldest first: run ids start with their start time.
func feedFiles(path string) (files []string, single bool, err error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, false, err
	}
	if !st.IsDir() {
		return []string{path}, true, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, false, err
	}
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".jsonl") {
			files = append(files, filepath.Join(path, e.Name()))
		}
	}
	sort.Strings(files)
	return files, false, nil
}

// safe quotes text that holds control or bidirectional characters: file
// names in a feed directory and reasons that quote a feed are chosen by
// whoever writes there.
func safe(s string) string {
	for _, r := range s {
		if osc7501.Control(r) || osc7501.Bidi(r) {
			return strconv.Quote(s)
		}
	}
	return s
}

// reason is err without the path an *os.PathError repeats, escaped.
func reason(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return safe(pe.Op + ": " + pe.Err.Error())
	}
	return safe(strings.TrimPrefix(err.Error(), "statusfeed: "))
}
