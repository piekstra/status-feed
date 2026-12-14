package statusfeed

import (
	"os"
	"strings"
)

func readHostIdentity() (boot, pidns string) {
	if b, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		boot = fingerprint("boot", strings.TrimSpace(string(b)))
	}
	if ns, err := os.Readlink("/proc/self/ns/pid"); err == nil {
		pidns = fingerprint("pidns", ns)
	}
	return boot, pidns
}
