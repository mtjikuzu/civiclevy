package credential

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestE14pCredentialOperations(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	seedTaxpayer(t, st, "taxpayer-1")
	seedTaxpayer(t, st, "taxpayer-2")
	seedCredentials(t, st)
	invalidateTaxpayerCredentials(t, st)
	entries, err := audit.ReadMutationAudit(t.Context(), st, "credentials:taxpayer-1")
	if err != nil || len(entries) != 4 {
		t.Fatalf("credential evidence = %+v, %v", entries, err)
	}
	for i, e := range entries {
		if e.Actor != "credential-service" || e.Channel != audit.ChannelService || e.Role != "service" || e.VersionReference != entries[i%2].VersionReference {
			t.Fatal(e)
		}
		if i < 2 && (e.Action != "credential_issued" || e.PreviousState != statusPending || e.NextState != StatusValid) {
			t.Fatal(e)
		}
		if i >= 2 && (e.Action != "credential_revoked" || e.PreviousState != StatusValid || e.NextState != StatusInvalid) {
			t.Fatal(e)
		}
	}
}
