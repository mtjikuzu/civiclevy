package countrypack

import (
	"fmt"
	"strings"
	"time"
)

var utcReferencePack = &Pack{Timezone: "UTC"}

// StatutoryDay resolves instant to the statutory local day YYYY-MM-DD in the
// pack's timezone. A nil pack or blank timezone keeps the UTC reference
// behaviour for pure helpers; an unusable zone panics because loaded packs
// are validated at startup.
func StatutoryDay(pack *Pack, instant time.Time) string {
	if pack == nil || strings.TrimSpace(pack.Timezone) == "" {
		pack = utcReferencePack
	}
	day, err := pack.LocalDay(instant)
	if err != nil {
		panic(fmt.Sprintf("countrypack statutory day: %v", err))
	}
	return day
}

// StatutoryDayPlus resolves instant to its statutory local day and adds days.
func StatutoryDayPlus(pack *Pack, instant time.Time, days int) string {
	date, err := time.Parse(time.DateOnly, StatutoryDay(pack, instant))
	if err != nil {
		panic(fmt.Sprintf("countrypack statutory day: %v", err))
	}
	return date.AddDate(0, 0, days).Format(time.DateOnly)
}
