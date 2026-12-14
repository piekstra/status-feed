//go:build unix

package statusfeed

import (
	"fmt"
	"os"
	"syscall"
)

// openNoFollow opens a feed file without following a symbolic link, and
// refuses one another user owns.
func openNoFollow(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Getuid() {
		f.Close()
		return nil, fmt.Errorf("statusfeed: %s belongs to another user", path)
	}
	return f, nil
}
