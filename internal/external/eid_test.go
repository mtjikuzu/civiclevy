package external

import (
	"testing"
	"testing/fstest"
)

func TestEIDRequiresCompleteVerifiedClaimsForPrincipal(t *testing.T) {
	t.Parallel()
	d := LocalEID{Files: fstest.MapFS{
		"valid.json":   {Data: []byte(`{"principal":"owner","verified":true,"subject":"one","given_names":"A","family_name":"B","gender":"F","citizenship":"HOME","birth_date":"1990-01-01","vital_status":"alive","document_kind":"card","document_number":"000000001","issuing_country":"HOME","evidence_token":"PROOF12345"}`)},
		"partial.json": {Data: []byte(`{"principal":"owner","verified":true}`)},
	}}
	for _, handle := range []string{"../valid", "unknown", "partial", "valid"} {
		c, ok := d.Verify(handle, "owner")
		if ok != (handle == "valid") || c.LogValue().String() != "[redacted]" {
			t.Errorf("unexpected result for %s", handle)
		}
	}
}
