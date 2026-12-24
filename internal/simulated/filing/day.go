package filing

import (
	"fmt"
	"time"
)

const isoDateLayout = "2006-01-02"

func validDay(day string) bool {
	parsed, err := time.Parse(isoDateLayout, day)
	return err == nil && parsed.Format(isoDateLayout) == day
}

func parseDay(value string) (time.Time, error) {
	day, err := time.Parse(isoDateLayout, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse day %q: %w", value, err)
	}
	return day, nil
}
