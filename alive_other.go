//go:build !darwin && !linux && !windows

package statusfeed

import "time"

// processStart cannot read a start time here, so Alive reads every run as
// lost rather than trusting a pid that may have been reused.
func processStart(int) (time.Time, bool) { return time.Time{}, false }
