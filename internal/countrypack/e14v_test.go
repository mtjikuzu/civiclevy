package countrypack

import "testing"

func TestE14vCustomsPublicationGrantRequiresMasterID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		fields []string
	}{
		{"missing master ID", []string{"party_address"}},
		{"unknown exchange field", []string{"trader_id", "unapproved_detail"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				for _, raw := range arr(m, "grants") {
					g := raw.(map[string]any)
					if g["purpose"] == "trader publication" {
						set(g, "fields", tc.fields)
					}
				}
			})
			assertNamedFailure(t, err, "grants", "")
		})
	}
}
