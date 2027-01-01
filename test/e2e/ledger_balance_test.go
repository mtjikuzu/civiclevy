package e2e

import (
	"net/http"
	"testing"
	"time"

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

func TestLedgerBalanceScopeFollowsAcceptedTransfer(t *testing.T) {
	t.Parallel()
	a := a1sStartApp(t, "balance-transfer", testInstant)
	party := a1sRegisterIndividual(t, a)
	a.syncFiling(t)
	a1sApplyHandoff(t, a, party.vat.firstPosting(a1sKindDebit, 120000, ""))
	transfer := a1sApproveTransfer(t, a, a1sOpenRelocation(t, a, party))
	a.finishDelivery(t)

	assertLedgerOfficeScope(t, party, "handed over", "A", http.StatusOK, http.StatusNotFound)
	resp := journeyCall(t, a, "accept transfer", http.MethodPost,
		j52TransferPath(transfer.Reference, "accept"), testTokenSupervisorB, "")
	journeyStatus(t, "accept transfer", resp, http.StatusOK)
	assertLedgerOfficeScope(t, party, "accepted before delivery", "A", http.StatusNotFound, http.StatusOK)
	a.clock.Set(testInstant.Add(24 * time.Hour))
	assertLedgerOfficeScope(t, party, "projection delayed", "A", http.StatusNotFound, http.StatusOK)
	a.finishDelivery(t)
	assertLedgerOfficeScope(t, party, "projection caught up", "B", http.StatusNotFound, http.StatusOK)
}

// The live office grant changes on acceptance, before the ledger projection catches up.
func assertLedgerOfficeScope(t *testing.T, party *a1sParty, step, projected string, wantA, wantB int) {
	t.Helper()
	a := party.a
	account := "/api/v1/taxpayer-accounts/" + party.vat.accountRef()
	balance := a1sTaxpayersPath + party.taxpayerRef + "/account-balance"

	if got := readJSONString(t, a.accountingStore,
		`SELECT office FROM registration_view WHERE registration_reference=$1`, party.vat.reference); got != projected {
		t.Fatalf("%s: projected office = %q, want %q", step, got, projected)
	}
	for token, status := range map[string]int{cast.LedgerMaker.Token: wantA, cast.AccountingOfficerB.Token: wantB} {
		for _, path := range []string{balance, account} {
			resp := journeyCall(t, a, step, http.MethodGet, path, token, "")
			if err := expectStatus(step+" "+token+" "+path, resp, status); err != nil {
				t.Error(err)
			}
		}
	}
	search := journeyCall(t, a, step, http.MethodGet, accounting.RefundableBalancesPath+"?minimum=0.00", cast.LedgerMaker.Token, "")
	rows := journeyDecodeResponse[[]accounting.RefundableBalance](t, step, search, http.StatusOK)
	wantRows := 0
	if wantA == http.StatusOK {
		wantRows = 1
	}
	if len(rows) != wantRows {
		t.Errorf("%s: office A search returned %d rows", step, len(rows))
	}
}
