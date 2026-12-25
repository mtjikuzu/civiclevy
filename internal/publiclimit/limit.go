// Package publiclimit enforces the country pack's rolling anonymous public
// lookup limits for registry and Filing public verification routes.
package publiclimit

import (
	"sync"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

type hit struct {
	client string
	at     time.Time
}

// Window holds admitted anonymous requests for a rolling minute and enforces
// both the per-client and overall limits from the pack's PublicLookup policy.
type Window struct {
	mu       sync.Mutex
	accepted []hit
}

// Admit records one attempt by client at now when both rolling limits allow
// it, returning zero. When a limit refuses the attempt it returns how long
// until the request that must expire before another attempt is admitted.
func (w *Window) Admit(client string, now time.Time, limits countrypack.PublicLookup) time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	cutoff := now.Add(-time.Minute)
	for len(w.accepted) > 0 && !w.accepted[0].at.After(cutoff) {
		w.accepted = w.accepted[1:]
	}
	count := 0
	for i := len(w.accepted) - 1; i >= 0; i-- {
		h := w.accepted[i]
		if h.client == client {
			count++
		}
		if count >= limits.PerClientPerMinute || len(w.accepted)-i >= limits.OverallPerMinute {
			return h.at.Add(time.Minute).Sub(now)
		}
	}
	w.accepted = append(w.accepted, hit{client, now})
	return 0
}
