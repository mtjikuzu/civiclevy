package registration

import (
	"net/http"
	"testing"
)

func submitBankAmendment(t *testing.T, s *testServer, replacement string, want int) string {
	t.Helper()
	proposed := individualWith("000000001", "Ada", "Lovelace")
	proposed["annual_turnover"] = "500000.00"
	if replacement == "" {
		delete(proposed, "bank_reference")
	} else {
		proposed["bank_reference"] = replacement
	}
	draft := createAmendment(t, s, proposed)
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(draft.Reference), mustJSON(t, map[string]any{
		"revision": 1, "step_up_proof": "step-up-proof-123", "evidence_references": []string{"BANKPROOF12345"},
	}), "")
	assertStatus(t, rec, want)
	return draft.Reference
}

func TestE2pActiveVATRefusesRemovalAndKeepsEffectiveBank(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app, _ := e3aActiveVAT(t, s, "000000001", "Ada", "Lovelace")
	insertRefundPayout(t, s, app.TaxpayerRef, "refund-before-removal", "pending")
	ref := submitBankAmendment(t, s, "", http.StatusConflict)
	if state := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference=$1`, ref); state != StateDraft {
		t.Fatalf("state = %s", state)
	}
	assertRefundState(t, s, "refund-before-removal", "pending")
	assertTier3ChangesStillPending(t, s, app.Party)
}

func TestE2pVerifiedReplacementKeepsPriorBankInHistory(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app, _ := e3aActiveVAT(t, s, "000000001", "Ada", "Lovelace")
	allowNewBankToken(t, s)
	ref := submitBankAmendment(t, s, e2eNewBankToken, http.StatusOK)
	assertTier3SelfApprovalDenied(t, s, app.Party, ref)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	if effectiveBank(t, s, app.Party, 2) != e2eNewBankToken || effectiveBank(t, s, app.Party, 1) != "BANKREF12345" {
		t.Fatal("expected verified replacement and retained prior account")
	}
}

func TestE2pOnlyPackRefundTypesBlockRemovalAtSubmission(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.svc.pack.Taxes.RefundTypes = []string{"income_tax"}
	e3aActiveVAT(t, s, "000000001", "Ada", "Lovelace")
	submitBankAmendment(t, s, "", http.StatusOK)
}

func TestE2pUnverifiedReplacementCannotDisplaceEffectiveBank(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app, _ := e3aActiveVAT(t, s, "000000001", "Ada", "Lovelace")
	ref := submitBankAmendment(t, s, "BANKNOPE0009", http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusConflict)
	assertTier3ChangesStillPending(t, s, app.Party)
}
