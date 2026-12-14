package statusfeed

import "time"

// clockSlack allows for a process start time and a run line's t being read
// from clocks of different resolution.
const clockSlack = time.Second

// Alive reports whether a process with pid runs and started no later than
// since, so a pid the system has since given to another process does not
// count. It is the liveness check SPEC.md asks of a host; pass it to
// Feed.Condition. It returns false when the start time cannot be read, so an
// unverifiable run reads as lost rather than running.
func Alive(pid int, since time.Time) bool {
	if pid <= 0 {
		return false
	}
	started, ok := processStart(pid)
	return ok && !started.After(since.Add(clockSlack))
}
