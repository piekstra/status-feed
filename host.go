package statusfeed

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"
)

// hostIdentity is this machine's boot session and, on Linux, this process's
// pid namespace: what a pid is relative to.
var hostIdentity = sync.OnceValues(readHostIdentity)

// Here is the host reading feeds, as Feed.Condition needs it: the boot
// session and pid namespace its pids are relative to (as fingerprints, the
// form a run line carries), how it checks a pid, and the time.
type Here struct {
	Boot  string
	PIDNS string
	// Alive reports whether a process with pid runs and started no later
	// than since; nil means Alive, the package's own check.
	Alive func(pid int, since time.Time) bool
	// Now is the time every liveness rule is judged at; the zero time means
	// time.Now() at each call.
	Now time.Time
}

// now is h.Now, or the current time when h leaves it unset.
func (h Here) now() time.Time {
	if h.Now.IsZero() {
		return time.Now()
	}
	return h.Now
}

// ThisHost is Here for the machine and process this runs in, at now.
func ThisHost(now time.Time) Here {
	boot, pidns := hostIdentity()
	return Here{Boot: boot, PIDNS: pidns, Alive: Alive, Now: now}
}

// sameHost reports whether a pid in r can be checked from h: a run that names
// a boot session or pid namespace other than h's, or one h cannot read, was
// written where its pid means another process.
func (h Here) sameHost(r RunInfo) bool {
	return (r.Boot == "" || r.Boot == h.Boot) && (r.PIDNS == "" || r.PIDNS == h.PIDNS)
}

// fingerprint is a short, one-way form of a machine identity: enough to tell
// two apart, without putting the raw boot id in a file a host may keep.
func fingerprint(kind, raw string) string {
	if raw == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("status-feed/" + kind + "/" + raw))
	return hex.EncodeToString(sum[:8])
}
