package countrypack

import (
	"errors"
	"slices"
	"strings"
	"time"
)

// ErrMissingPolicy means no row covers the evaluation day in this edition.
var ErrMissingPolicy = errors.New("missing policy")

// DatedTable holds one policy key's rows. Each interval includes From and
// excludes Until. An omitted end runs through the edition's final day.
type DatedTable[T any] []DatedRow[T]

// DatedRow identifies a policy value and its effective interval.
type DatedRow[T any] struct {
	ID    string `json:"id"`
	From  string `json:"from"`
	Until string `json:"until,omitempty"`
	Value T      `json:"value"`
}

func validDay(day string) bool {
	_, err := time.Parse(isoDateLayout, day)
	return err == nil
}

func (row DatedRow[T]) validInterval() bool {
	return validDay(row.From) && (row.Until == "" || validDay(row.Until) && row.Until > row.From)
}

// validate checks continuous coverage without reordering checksummed data.
func (rows DatedTable[T]) validate(p *Pack, setting string) error {
	ordered := slices.Clone(rows)
	slices.SortFunc(ordered, func(a, b DatedRow[T]) int { return strings.Compare(a.From, b.From) })
	seen := make(map[string]bool, len(rows))
	next := p.ValidFrom
	for _, row := range ordered {
		if strings.TrimSpace(row.ID) == "" || seen[row.ID] {
			return invalid(setting, "expected unique nonempty row IDs")
		}
		seen[row.ID] = true
		if !row.validInterval() {
			return invalid(setting, "invalid date interval")
		}
		if row.From != next || row.From > p.ValidUntil {
			return invalid(setting, "rows must cover the edition without gaps or overlap")
		}
		next = row.Until
	}
	if len(rows) == 0 || next != "" && next <= p.ValidUntil {
		return invalid(setting, "missing coverage through final edition day")
	}
	return nil
}

// Lookup selects a row from a validated table using only the supplied day.
func (rows DatedTable[T]) Lookup(p *Pack, day string) (DatedRow[T], error) {
	if validDay(day) && day >= p.ValidFrom && day <= p.ValidUntil {
		for _, row := range rows {
			if day >= row.From && (row.Until == "" || day < row.Until) {
				return row, nil
			}
		}
	}
	return DatedRow[T]{}, ErrMissingPolicy
}
