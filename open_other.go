//go:build !unix

package statusfeed

import (
	"fmt"
	"os"
)

// openNoFollow opens a feed file, refusing a symbolic link and anything but
// a regular file. It checks the path, opens it, and refuses the open file
// unless it is the one checked, so a swap in between is caught. File owners
// are not checked here.
func openNoFollow(path string) (*os.File, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: not a regular file", ErrRefused)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !os.SameFile(before, after) || !after.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%w: the file changed while it was opened", ErrRefused)
	}
	return f, nil
}
