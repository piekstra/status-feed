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
      names. A child run is shown under its parent.
  statusfeed validate <file>...
      Lists every line a reader would ignore, as file:line: reason.
      Exits 1 when there is one. A host also ignores a file whose name is
      not its run id; validate does not check the name.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(stdout, usage)
		return 0
	}
	switch args[0] {
	case "show":
		return show(args[1:], stdout, stderr)
	case "validate":
		return validate(args[1:], stdout, stderr)
	}
	fmt.Fprintf(stderr, "statusfeed: unknown command %q\n\n%s", args[0], usage)
	return 2
}

type shown struct {
	File      string               `json:"file"`
	Condition statusfeed.Condition `json:"condition"`
	*statusfeed.Feed
}

func show(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print each run's derived state as JSON")
	if err := fs.Parse(args); err != nil {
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
	files, err := feedFiles(path)
	if err != nil {
		fmt.Fprintf(stderr, "statusfeed: %s: %s\n", safe(path), reason(err))
		return 1
	}
	var runs []shown
	for _, f := range files {
		feed, err := statusfeed.ReadFile(f)
		if err != nil {
			// One unreadable file never hides the others, and its name,
			// which whoever writes in the directory chose, is escaped.
			fmt.Fprintf(stderr, "statusfeed: skipping %s: %s\n", safe(f), reason(err))
			continue
		}
		runs = append(runs, shown{File: f, Condition: feed.Condition(alive), Feed: feed})
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if runs == nil {
			runs = []shown{}
		}
		enc.Encode(runs)
		return 0
	}
	if len(runs) == 0 {
		fmt.Fprintln(stdout, "No runs.")
		return 0
	}
	// ReadFile ties each run id to its file name, so ids are unique here.
	byID := map[string]bool{}
	for _, r := range runs {
		byID[r.Run.Run] = true
	}
	children := map[string][]shown{}
	var top []shown
	for _, r := range runs {
		if r.Run.Parent != "" && r.Run.Parent != r.Run.Run && byID[r.Run.Parent] {
			children[r.Run.Parent] = append(children[r.Run.Parent], r)
		} else {
			top = append(top, r)
		}
	}
	// A visited set stops parent loops; runs only a loop reaches are shown
	// at the top afterwards.
	seen := map[string]bool{}
	var walk func(r shown, depth int)
	walk = func(r shown, depth int) {
		if seen[r.Run.Run] {
			return
		}
		seen[r.Run.Run] = true
		render(stdout, r, strings.Repeat("    ", depth))
		for _, c := range children[r.Run.Run] {
			walk(c, depth+1)
		}
	}
	first := true
	for _, group := range [][]shown{top, runs} {
		for _, r := range group {
			if seen[r.Run.Run] {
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

// safe quotes a file name that holds control or bidirectional characters,
// since names in a feed directory are chosen by whoever writes there.
func safe(name string) string {
	for _, r := range name {
		if osc7501.Control(r) || osc7501.Bidi(r) {
			return strconv.Quote(name)
		}
	}
	return name
}

// reason is err without the path an *os.PathError repeats, escaped like a
// file name, since a reason can quote what a feed's writer wrote.
func reason(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return safe(pe.Op + ": " + pe.Err.Error())
	}
	return safe(strings.TrimPrefix(err.Error(), "statusfeed: "))
}

func render(w io.Writer, r shown, pad string) {
	head := []string{r.Run.Run, strings.TrimSpace(r.Run.App + " " + r.Run.Version), string(r.Condition)}
	if r.Run.Title != "" {
		head = append(head, r.Run.Title)
	}
	fmt.Fprintf(w, "%s%s\n", pad, strings.Join(head, " | "))
	for _, rec := range r.Live(r.Condition) {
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
	for _, a := range r.Blocked(r.Condition) {
		target := a.Command
		if target == "" {
			target = a.URL
		}
		fmt.Fprintf(w, "%s  Action: %s: %s\n", pad, a.Label, target)
	}
	for _, l := range r.Links {
		fmt.Fprintf(w, "%s  Link: %s %s\n", pad, l.Label, l.URL)
	}
	for _, n := range r.Notes {
		fmt.Fprintf(w, "%s  Note (%s): %s\n", pad, n.Level, n.Msg)
	}
	switch {
	case r.End != nil:
		fmt.Fprintf(w, "%s  End: %s, exit %d: %s\n", pad, r.End.State, r.End.Exit, r.End.Msg)
	case r.Condition == statusfeed.Lost:
		fmt.Fprintf(w, "%s  End: none; process %d is gone, so the run stopped without reporting\n", pad, r.Run.PID)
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
	}
	if bad {
		return 1
	}
	return 0
}

// readLines checks a file's lines without the host's file-name rule, so a
// copy saved under another name can still be validated.
func readLines(path string) (*statusfeed.Feed, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return statusfeed.Read(f)
}

// feedFiles is path itself, or the .jsonl files directly in it, oldest
// first: run ids start with their start time.
func feedFiles(path string) ([]string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return []string{path}, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".jsonl") {
			out = append(out, filepath.Join(path, e.Name()))
		}
	}
	sort.Strings(out)
	return out, nil
}

// alive reports whether pid runs. It cannot check the process's start time,
// so a reused pid reads as running; hosts check both (SPEC.md).
func alive(pid int, _ time.Time) bool { return processRuns(pid) }
