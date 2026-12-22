package outbound

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestE16dRequestVersionsPreserveBusinessKeys(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		current Request
		legacy  string
	}{
		{YearEndChangeRequest("change", "party", "payer", "03-31", "06-30", testTime), `{"amendment":"change","kind":"year_end_change","previous_year_end":"03-31","new_year_end":"06-30"}`},
		{SectorTransferRequest("change", "party", "payer", "001", "002", testTime), `{"amendment":"change","kind":"sector_transfer","previous_sector":"001","new_sector":"002"}`},
		{CertificateReplacementRequest("change", "party", "payer", []string{"name"}, testTime), `{"amendment":"change","kind":"certificate_replacement","changed_fields":["name"]}`},
	} {
		t.Log(tc.current.Kind)
		var legacy Request
		if err := json.Unmarshal([]byte(tc.legacy), &legacy); err != nil {
			t.Fatal(err)
		}
		if err := legacy.ValidateSchema(); err != nil {
			t.Fatal(err)
		}
		if tc.current.PayloadSchema != domain.VersionOne("Request") || tc.current.Key != RequestKey(legacy.Amendment, legacy.Kind) {
			t.Fatalf("unexpected request: %+v", tc.current)
		}
		future := tc.current
		future.SchemaVersion = 99
		if err := future.valid(); !errors.Is(err, domain.ErrUnknownVersion) {
			t.Fatalf("future version error = %v", err)
		}
	}
}
