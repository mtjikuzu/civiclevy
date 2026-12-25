package countrypack

import (
	"math"
	"time"
)

// ReliefHoldFreshnessTolerance returns the pack tolerance for judging whether
// Filing's relief hold checkpoint is fresh against a run's cutoff.
func (p *Pack) ReliefHoldFreshnessTolerance() time.Duration {
	if p == nil {
		return 0
	}
	return time.Duration(p.Filing.ReliefHoldFreshnessMinutes) * time.Minute
}

func (p *Pack) checkReliefHoldFreshness() error {
	minutes := p.Filing.ReliefHoldFreshnessMinutes
	if minutes <= 0 || int64(minutes) > math.MaxInt64/int64(time.Minute) {
		return invalid("filing.reliefHoldFreshnessMinutes", reasonImpossibleRange)
	}
	return nil
}
