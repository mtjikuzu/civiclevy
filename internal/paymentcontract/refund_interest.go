package paymentcontract

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// RefundInterestInterval is one inclusive calendar-day interval. Both dates
// are YYYY-MM-DD and To is the last day that earns interest.
type RefundInterestInterval struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// RefundInterestDueV2 reports the cumulative dated intervals of delay for a refund.
type RefundInterestDueV2 struct {
	Refund
	Intervals []RefundInterestInterval `json:"intervals"`
}

// Subject orders interest instructions by refund reference.
func (p *RefundInterestDueV2) validate(v *validator) {
	p.Refund.validate(v)
	v.intervals("/intervals", p.Intervals)
}

func (v *validator) intervals(path string, rows []RefundInterestInterval) {
	if len(rows) == 0 {
		v.issue(path, "positive_required")
		return
	}
	valid := true
	for i, row := range rows {
		rowPath := fmt.Sprintf("%s/%d", path, i)
		valid = v.intervalDates(rowPath, row.From, row.To) && valid
	}
	if valid && refundIntervalsOverlap(rows) {
		v.issue(path, "interval_overlap")
	}
}

func (v *validator) intervalDates(path, from, to string) bool {
	if _, err := time.Parse(time.DateOnly, from); err != nil {
		v.issue(path+"/from", "date_invalid")
		return false
	}
	if _, err := time.Parse(time.DateOnly, to); err != nil {
		v.issue(path+"/to", "date_invalid")
		return false
	}
	if to < from {
		v.issue(path, "interval_reversed")
		return false
	}
	return true
}

// refundIntervalsOverlap checks inclusive YYYY-MM-DD intervals without
// mutating the caller's list. Callers supply valid dates.
func refundIntervalsOverlap(rows []RefundInterestInterval) bool {
	ordered := slices.Clone(rows)
	slices.SortFunc(ordered, func(a, b RefundInterestInterval) int {
		if c := strings.Compare(a.From, b.From); c != 0 {
			return c
		}
		return strings.Compare(a.To, b.To)
	})
	for i := 1; i < len(ordered); i++ {
		if ordered[i].From <= ordered[i-1].To {
			return true
		}
	}
	return false
}
