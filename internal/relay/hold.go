package relay

import (
	"math/rand/v2"
	"time"
)

// holdBackoffMin/Max bound the delay between held retry rounds. Production uses
// the owner's 5s-to-60s policy; tests may temporarily shorten these durations.
var (
	holdBackoffMin = 5 * time.Second
	holdBackoffMax = 60 * time.Second
)

// holdBackoff returns the delay after the given held round. It doubles from
// five seconds, caps the base at one minute, and adds bounded jitter so held
// requests do not wake in lockstep.
func holdBackoff(round int) time.Duration {
	if round < 1 {
		round = 1
	}
	delay := holdBackoffMin
	for i := 1; i < round && delay < holdBackoffMax; i++ {
		delay *= 2
	}
	if delay > holdBackoffMax {
		delay = holdBackoffMax
	}
	if delay <= 0 {
		return 0
	}
	jitter := time.Duration(rand.Int64N(int64(delay)/4 + 1))
	if delay+jitter > holdBackoffMax {
		return holdBackoffMax
	}
	return delay + jitter
}

const holdKeepaliveInterval = 15 * time.Second
