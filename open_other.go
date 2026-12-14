//go:build !unix

package statusfeed

import (
	"fmt"
	"os"
)

// openNoFollow opens a feed file, refusing a symbolic link and anything but
// a regular file.
func openNoFollow(path string) (*os.File, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: not a regular file", ErrRefused)
	}
	return os.Open(path)
}
