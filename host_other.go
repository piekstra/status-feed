//go:build !darwin && !linux

package statusfeed

// readHostIdentity names no identity here, so a reader compares pids alone.
func readHostIdentity() (boot, pidns string) { return "", "" }
