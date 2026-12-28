package calc

import (
	"errors"
	"fmt"
	"time"
)

// Set-off ordering strategies accepted by a country pack.
const (
	SetOffOrderAccountOrder   = "account_order"
	SetOffOrderOldestDueFirst = "oldest_due_first"

	SetOffPlanInstalmentsExcluded  = "excluded"
	SetOffPlanInstalmentsTailFirst = "tail_first"
)

// ParseSetOffOrder returns the effective ordering strategy. An empty setting
// keeps the historical account order used by packs that predate the setting.
func ParseSetOffOrder(order string) (string, error) {
	switch order {
	case "", SetOffOrderAccountOrder:
		return SetOffOrderAccountOrder, nil
	case SetOffOrderOldestDueFirst:
		return SetOffOrderOldestDueFirst, nil
	default:
		return "", errors.New("unknown set-off order")
	}
}

// ParseSetOffPlanInstalments returns how a refund's set-off treats plan
// instalments. An empty setting keeps the behaviour of packs that predate it.
func ParseSetOffPlanInstalments(value string) (string, error) {
	switch value {
	case "", SetOffPlanInstalmentsExcluded:
		return SetOffPlanInstalmentsExcluded, nil
	case SetOffPlanInstalmentsTailFirst:
		return SetOffPlanInstalmentsTailFirst, nil
	default:
		return "", errors.New("unknown set-off plan instalments rule")
	}
}

// StatuteBarred reports whether the due day is more than the limitation years
// before the reference day. A debt due exactly whole years earlier is not
// older than the limitation period.
func StatuteBarred(dueDay, onDay string, years int) (bool, error) {
	if years < 0 {
		return false, errors.New("negative limitation years")
	}
	due, err := time.Parse(time.DateOnly, dueDay)
	if err != nil {
		return false, fmt.Errorf("invalid due day: %w", err)
	}
	on, err := time.Parse(time.DateOnly, onDay)
	if err != nil {
		return false, fmt.Errorf("invalid reference day: %w", err)
	}
	return due.AddDate(years, 0, 0).Before(on), nil
}
