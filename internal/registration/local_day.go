package registration

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// localDay resolves the statutory local day for an instant in the pack's
// timezone. A loaded pack is validated to carry a usable timezone; callers
// without a pack (tests of pure helpers) keep the reference UTC behaviour.
func localDay(pack *countrypack.Pack, instant time.Time) string {
	return countrypack.StatutoryDay(pack, instant)
}
