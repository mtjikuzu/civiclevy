package countrypack

import "testing"

func TestE13hReferencePolicy(t *testing.T) {
	t.Parallel()
	for _, policy := range []string{"", "plaintext", "disabled", "hmac-sha256"} {
		_, err := loadMutated(t, func(m map[string]any) { obj(m, "identity")["eidReference"] = policy })
		if (err == nil) != (policy == "disabled" || policy == "hmac-sha256") {
			t.Errorf("policy %q: %v", policy, err)
		}
	}
}
