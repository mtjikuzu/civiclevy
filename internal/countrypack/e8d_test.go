package countrypack

import (
	"strings"
	"testing"
)

func TestE8dWalkInProofMinimumsMustBePositive(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"walkInIdentityProofs", "walkInAttorneyProofs"} {
		_, err := loadMutated(t, func(m map[string]any) { set(obj(m, "mandates"), field, 0) })
		if err == nil || !strings.Contains(err.Error(), "mandates."+field) {
			t.Fatalf("invalid %s: %v", field, err)
		}
	}
}
