package e2e

import (
	"net/http"
	"testing"
)

func TestFiledVATPlanClearsClosure(t *testing.T) {
	t.Parallel()
	w := jp20Start(t, "filed-plan", "")
	p := a1sRegisterIndividual(t, w.a)
	w.a.finishDelivery(t)
	verifyClosurePayout(t, w.a, p.taxpayerRef)
	clk := newFilingClock(t, w.a)
	clk.toDay(epFiledDay)
	fileVATDebt(t, p, jp20ArrearsLabel, jp20Arrears)
	clk.toDay(jp20PlanDay)
	completeFiledPlan(t, w, jp20Taxpayer{party: p, account: p.vat.accountRef()})
	closeSettledAccount(t, p, testTokenMakerA, testTokenCheckerA)
	finishMoneyJourney(t, w.a)
}

func TestPaidVATTransfersBetweenOffices(t *testing.T) {
	t.Parallel()
	a := epStartApp(t, "paid-transfer")
	transferSettledVAT(t, paidVAT(t, a))
	finishMoneyJourney(t, a)
}

// One liability receives a partial collection before the taxpayer finances
// the remaining 5000.00. All three collections share one statement chain.
func TestSingleAccountLifecycle(t *testing.T) {
	t.Parallel()
	w := jp20Start(t, "single-account", "")
	p := fileAndCollectVAT(t, w, 1000000)
	account := p.vat.accountRef()
	requireJourneyEqual(t, "remaining debt", mpAccount(t, w.a, p.taxpayerRef, p.vat.reference).Amount, "5000.00")
	newFilingClock(t, w.a).toDay(jp20PlanDay)
	completeFiledPlan(t, w, jp20Taxpayer{party: p, account: account})
	transferSettledVAT(t, p)
	requireJourneyEqual(t, "account after transfer", p.vat.accountRef(), account)
	closeSettledAccount(t, p, testTokenMakerB, testTokenCheckerB)
	finishMoneyJourney(t, w.a)
}

func transferSettledVAT(t *testing.T, p *a1sParty) {
	t.Helper()
	a := p.a
	path := "/api/v1/taxpayers/" + p.tin
	requireJourneyEqual(t, "original office", j52ReadDossier(t, a, testTokenCheckerA, path).Office, "A")
	journeyProblem(t, "before handover", journeyCall(t, a, "before handover", http.MethodGet, path, testTokenMakerB, ""), http.StatusNotFound)
	handed := a1sApproveTransfer(t, a, a1sOpenRelocation(t, a, p))
	if warning, ok := a1sBalanceWarning(handed.Warnings, a1sVAT); ok {
		t.Fatalf("settled VAT warning: %+v", warning)
	}
	requireJourneyEqual(t, "sending office", j52ReadDossier(t, a, testTokenCheckerA, path).Office, "A")
	requireJourneyEqual(t, "handover grant", j52ReadDossier(t, a, testTokenMakerB, path).Office, "A")
	a.finishDelivery(t)
	assertLedgerOfficeScope(t, p, "paid handover", "A", http.StatusOK, http.StatusNotFound)
	resp := journeyCall(t, a, "accept", http.MethodPost, j52TransferPath(handed.Reference, "accept"), testTokenSupervisorB, "")
	accepted := journeyDecodeResponse[j52TransferCase](t, "accept", resp, http.StatusOK)
	requireJourneyEqual(t, "transfer", accepted.State, "accepted")
	check := func(projected string) {
		t.Helper()
		assertLedgerOfficeScope(t, p, "accepted transfer", projected, http.StatusNotFound, http.StatusOK)
		requireJourneyEqual(t, "receiving office", j52ReadDossier(t, a, testTokenCheckerB, path).Office, "B")
		journeyProblem(t, "former office", journeyCall(t, a, "former office", http.MethodGet, path, testTokenCheckerA, ""), http.StatusNotFound)
	}
	check("A")
	a.finishDelivery(t)
	check("B")
}
