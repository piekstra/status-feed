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
		return nil, fmt.Errorf("statusfeed: %q is not a regular file", path)
	}
	return os.Open(path)
}
