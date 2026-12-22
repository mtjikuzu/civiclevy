package credential

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestE14pCredentialOperations(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	seedTaxpayer(t, st, "taxpayer-1")
	seedTaxpayer(t, st, "taxpayer-2")
	seedCredentials(t, st)
	invalidateTaxpayerCredentials(t, st)
	for _, ref := range []string{"cred-1", "cred-2"} {
		entries, err := audit.ReadMutationAudit(t.Context(), st, ref)
		if err != nil || len(entries) != 2 || entries[0].Action != "credential_issued" || entries[1].Action != "credential_invalidated" {
			t.Fatalf("credential evidence = %+v, %v", entries, err)
		}
	}
}
