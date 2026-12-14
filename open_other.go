//go:build !unix

package statusfeed

import (
	"fmt"
	"os"
)

// openNoFollow opens a feed file, refusing a symbolic link.
func openNoFollow(path string) (*os.File, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("statusfeed: %s is a symbolic link", path)
	}
	return os.Open(path)
}
