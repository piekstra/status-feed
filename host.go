package statusfeed

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
)

// hostIdentity is this machine's boot session and, on Linux, this process's
// pid namespace: what a pid is relative to.
var hostIdentity = sync.OnceValues(readHostIdentity)

// sameHost reports whether a pid in r can be checked here: a run that names
// a boot session or pid namespace other than ours, or one we cannot read,
// was written where its pid means another process.
func sameHost(r RunInfo) bool {
	boot, pidns := hostIdentity()
	return (r.Boot == "" || r.Boot == boot) && (r.PIDNS == "" || r.PIDNS == pidns)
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
