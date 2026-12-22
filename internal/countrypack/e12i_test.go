package countrypack

import "testing"

func TestContactPolicy(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"required", "emailUniqueness", "phoneUniqueness"} {
		_, err := loadMutated(t, func(m map[string]any) { obj(m, "contact")[key] = "invalid" })
		if err == nil {
			t.Errorf("accepted invalid %s", key)
		}
	}
	for _, mode := range []string{"email", "phone", "either", "both"} {
		p, err := loadMutated(t, func(m map[string]any) {
			c := obj(m, "contact")
			c["required"] = mode
			delete(c, "emailUniqueness")
			c["phoneUniqueness"] = "blocking"
		})
		if err != nil || p.Contact.EmailUniqueness != "advisory" {
			t.Fatalf("%s policy: %v", mode, err)
		}
	}
}
