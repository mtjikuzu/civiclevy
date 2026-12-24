package registration

import (
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

var utcReferencePack = &countrypack.Pack{Timezone: "UTC"}

// localDay resolves the statutory local day for an instant in the pack's
// timezone. A loaded pack is validated to carry a usable timezone; callers
// without a pack (tests of pure helpers) keep the reference UTC behaviour.
func localDay(pack *countrypack.Pack, instant time.Time) string {
	if pack == nil || strings.TrimSpace(pack.Timezone) == "" {
		pack = utcReferencePack
	}
	day, err := pack.LocalDay(instant)
	if err != nil {
		panic(fmt.Sprintf("registration local day: %v", err))
	}
	return day
}
