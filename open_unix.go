//go:build unix

package statusfeed

import (
	"fmt"
	"os"
	"syscall"
)

// openNoFollow opens a feed file without following a symbolic link, refuses
// anything but a regular file its own user owns, and opens non-blocking so a
// FIFO put in its place cannot hang the reader.
func openNoFollow(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !st.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("statusfeed: %q is not a regular file", path)
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Getuid() {
		f.Close()
		return nil, fmt.Errorf("statusfeed: %q belongs to another user", path)
	}
	return f, nil
}
