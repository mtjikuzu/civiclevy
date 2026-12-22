package countrypack

import "testing"

func TestE7gEstablishmentCategoryCodes(t *testing.T) {
	t.Parallel()
	const field = "establishmentCategories"
	for _, codes := range [][]string{{""}, {" "}, {"outlet", "outlet"}} {
		_, err := loadMutated(t, func(m map[string]any) { set(m, field, codes) })
		assertNamedFailure(t, err, field, "")
	}
}
