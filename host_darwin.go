package statusfeed

import (
	"strings"

	"golang.org/x/sys/unix"
)

func readHostIdentity() (boot, pidns string) {
	id, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return "", ""
	}
	return clean(strings.TrimSpace(id), MaxIdentity), ""
}
