package countrypack

import "testing"

func TestE9gPackChecksExpiryPolicies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		family  string
		days    int
		offsets []int
	}{
		{"other", 365, nil}, {"registration", -1, nil}, {"registration", 0, []int{1}},
		{"tax_type", 30, []int{30}}, {"registration", 31, []int{7, 7}},
		{"deregistration_notice", 30, []int{-1}}, {"identity", 0, []int{0}},
		{"registration", 99999999, nil},
	} {
		_, err := loadMutated(t, func(m map[string]any) {
			c := obj(m, "credential")
			if tc.family == "identity" {
				c["identityReminderDays"] = tc.offsets
				return
			}
			obj(c, "validity")[tc.family] = CredentialValidity{Days: tc.days, ReminderDays: tc.offsets}
		})
		if err == nil {
			t.Errorf("accepted %+v", tc)
		}
	}
	_, err := loadMutated(t, func(m map[string]any) { delete(obj(m, "notices"), CertificateExpiry) })
	if err == nil {
		t.Fatal("accepted missing reminder templates")
	}
	_, err = loadMutated(t, func(m map[string]any) { delete(obj(m, "credential"), "validity") })
	if err != nil {
		t.Fatal(err)
	}
}
