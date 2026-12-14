package statusfeed

import (
	"os"
	"strings"
)

func readHostIdentity() (boot, pidns string) {
	if b, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		boot = clean(strings.TrimSpace(string(b)), MaxIdentity)
	}
	if ns, err := os.Readlink("/proc/self/ns/pid"); err == nil {
		pidns = clean(ns, MaxIdentity)
	}
	return boot, pidns
}
