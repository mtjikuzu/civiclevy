package filing

import (
	"fmt"
	"time"
)

// DefaultEscalationDays is the escalation day used when no pack policy is
// supplied to the pure clock function.
const DefaultEscalationDays = 90

const (
	obligationStateScheduled = "scheduled"
	obligationStateOpen      = "open"
	obligationStateOverdue   = "overdue"
	obligationStateEscalated = "escalated"
	obligationStateFiled     = "filed"
	obligationStateCancelled = "cancelled"
	obligationStateWaived    = "waived"
)

// ObligationClock is the live, read-only timing of an obligation on one
// statutory local day. DaysRemaining is set while a live obligation is not yet
// overdue; DaysOverdue is set once it is overdue or escalated. Terminal states
// carry neither.
type ObligationClock struct {
	State         string
	DaysRemaining *int
	DaysOverdue   *int
}

// ClockObligation computes an obligation's live state and day counts on today
// without writing anything. The stored state supplies terminal states and the
// escalation mark; time moves scheduled, open, overdue and escalated through
// the effective due date and the optional pack escalation day (default 90).
// Reads apply this function in memory and never write.
func ClockObligation(o Obligation, today string, escalationDays ...int) (ObligationClock, error) {
	day, err := parseStatutoryDay(today)
	if err != nil {
		return ObligationClock{}, fmt.Errorf("clock obligation %s: %w", o.Reference, err)
	}
	state, due, err := liveObligationState(o, day, escalationThreshold(escalationDays))
	if err != nil {
		return ObligationClock{}, err
	}
	out := ObligationClock{State: state}
	if !isLiveObligationState(state) {
		return out, nil
	}
	days := int(due.Sub(day) / (24 * time.Hour))
	if state == obligationStateOverdue || state == obligationStateEscalated {
		overdue := -days
		out.DaysOverdue = &overdue
		return out, nil
	}
	remaining := days
	out.DaysRemaining = &remaining
	return out, nil
}

func escalationThreshold(days []int) int {
	if len(days) == 0 {
		return DefaultEscalationDays
	}
	return days[0]
}

func liveObligationState(o Obligation, day time.Time, escalationDays int) (string, time.Time, error) {
	due, err := parseStatutoryDay(o.EffectiveDueDate)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("clock obligation %s: %w", o.Reference, err)
	}
	if !isTimeDrivenObligationState(o.State) {
		return o.State, due, nil
	}
	opens, err := parseStatutoryDay(o.OpensOn)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("clock obligation %s: %w", o.Reference, err)
	}
	switch {
	case day.Before(opens):
		return obligationStateScheduled, due, nil
	case !day.After(due):
		return obligationStateOpen, due, nil
	case o.State == obligationStateEscalated:
		return obligationStateEscalated, due, nil
	case escalationDays > 0 && int(day.Sub(due)/(24*time.Hour)) > escalationDays:
		return obligationStateEscalated, due, nil
	default:
		return obligationStateOverdue, due, nil
	}
}

func isTimeDrivenObligationState(state string) bool {
	switch state {
	case obligationStateScheduled, obligationStateOpen, obligationStateOverdue, obligationStateEscalated:
		return true
	default:
		return false
	}
}

func isLiveObligationState(state string) bool {
	return isTimeDrivenObligationState(state)
}

func parseStatutoryDay(day string) (time.Time, error) {
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid statutory day %q", day)
	}
	return parsed, nil
}
