package countrypack

import "testing"

func TestE11fInvalidAgeBandStartsRefusePack(t *testing.T) {
	t.Parallel()
	for _, starts := range [][]int{nil, {}, {1, 20}, {0, 0}, {0, 35, 25}, {0, 121}} {
		_, err := loadMutated(t, func(m map[string]any) { set(m, "ageBandStarts", starts) })
		assertNamedFailure(t, err, "ageBandStarts", "")
	}
}
