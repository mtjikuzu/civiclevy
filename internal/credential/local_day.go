package credential

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func localDay(pack *countrypack.Pack, instant time.Time) string {
	return countrypack.StatutoryDay(pack, instant)
}

func localDayPlus(pack *countrypack.Pack, instant time.Time, days int) string {
	return countrypack.StatutoryDayPlus(pack, instant, days)
}
