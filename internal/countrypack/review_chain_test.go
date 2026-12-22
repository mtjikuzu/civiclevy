package countrypack

import "testing"

func TestReviewChainValidation(t *testing.T) {
	t.Parallel()
	for _, chain := range [][]string{{}, {"maker"}, {"unknown"}, {"checker", "supervisor"}} {
		_, err := loadMutated(t, func(m map[string]any) {
			m["taxes"].(map[string]any)["types"].([]any)[0].(map[string]any)["reviewChain"] = chain
		})
		if (err == nil) != (len(chain) == 2) {
			t.Errorf("chain %v: %v", chain, err)
		}
	}
}
