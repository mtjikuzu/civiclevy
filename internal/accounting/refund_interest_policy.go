package accounting

// refundInterestCredit returns the interest an instruction credits after the
// de minimis floor and the taxpayer's annual cap. A zero floor or cap disables
// that limit. creditedThisYear already includes credit granted to the same
// taxpayer earlier in the calendar year, including on this payable.
func refundInterestCredit(due, posted, floor, cap, creditedThisYear int64) int64 {
	delta := due - posted
	if delta <= 0 || delta < floor {
		return 0
	}
	if cap <= 0 {
		return delta
	}
	remaining := cap - creditedThisYear
	if remaining <= 0 {
		return 0
	}
	if delta > remaining {
		return remaining
	}
	return delta
}
