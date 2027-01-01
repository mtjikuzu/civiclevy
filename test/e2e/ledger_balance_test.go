package e2e

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
)

func TestJL35ConsolidatedBalanceAfterActivation(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "jl35").url)
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{})
	a.dispatchPass(t)
	ref := mandatesTaxpayerByTIN(t, a, fx.TIN)
	get := func(token string) httpResult {
		return journeyCall(t, a, "consolidated balance", http.MethodGet, "/api/v1/taxpayers/"+ref+"/account-balance", token, "")
	}
	b := journeyDecodeResponse[accounting.ConsolidatedBalance](t, "new account", get(testTokenApplicant1), http.StatusOK)
	if b.Taxpayer != ref || len(b.Accounts) != 1 || b.Accounts[0].Registration != fx.VAT.Reference ||
		b.Accounts[0].Revision != 0 || b.Balance != "0.00" || b.CollectableArrears != b.Balance {
		t.Fatalf("activated account = %+v", b)
	}
	journeyProblem(t, "another taxpayer", get(testTokenApplicant2), http.StatusNotFound)
	postReturnForAccountRead(t, a, fx)
	posted := journeyDecodeResponse[accounting.ConsolidatedBalance](t, "assigned officer", get("accounting-a"), http.StatusOK)
	if len(posted.Accounts) != 1 || posted.Accounts[0].Revision != 1 || posted.Balance != "123.45" || posted.CollectableArrears != posted.Balance {
		t.Fatalf("posted balance = %+v", posted)
	}
	a.finishDelivery(t)
}
