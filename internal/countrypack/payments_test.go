package countrypack

import (
	"strings"
	"testing"
)

func TestPaymentsSectionRejectsUnknownSetting(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		m["payments"] = map[string]any{"refunds": map[string]any{}}
	})
	if err == nil || !strings.Contains(err.Error(), "refunds") {
		t.Fatalf("load = %v, want unknown payments setting error", err)
	}
}
