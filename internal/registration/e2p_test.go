package registration

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func submitBankAmendment(t *testing.T, s *testServer, replacement string) string {
	t.Helper()
	_, ref := submitBankAmendmentResponse(t, s, replacement, http.StatusOK)
	return ref
}

func submitBankAmendmentResponse(t *testing.T, s *testServer, replacement string, want int) (*httptest.ResponseRecorder, string) {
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
	return rec, draft.Reference
}

func assertBankChangeConflict(t *testing.T, rec *httptest.ResponseRecorder, reason, detail string) {
	t.Helper()
	assertStatus(t, rec, http.StatusConflict)
	problem := decodeProblem(t, rec)
	want := api.FieldError{Pointer: bankReferencePointer, Reason: reason, Detail: detail}
	if problem.Detail != "conflict" || len(problem.Errors) != 1 || problem.Errors[0] != want {
		t.Fatalf("bank conflict problem = %+v, want one error %+v", problem, want)
	}
}

func TestE2pActiveVATRefusesRemovalAndKeepsEffectiveBank(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app, _ := e3aActiveVAT(t, s, "000000001", "Ada", "Lovelace")
	insertRefundPayout(t, s, app.TaxpayerRef, "refund-before-removal", "pending")
	rec, ref := submitBankAmendmentResponse(t, s, "", http.StatusConflict)
	assertBankChangeConflict(t, rec, reasonReplacementBankRequired,
		"an active tax registration requires a verified replacement bank reference")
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
	ref := submitBankAmendment(t, s, e2eNewBankToken)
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
	submitBankAmendment(t, s, "")
}

func TestE2pUnverifiedReplacementCannotDisplaceEffectiveBank(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app, _ := e3aActiveVAT(t, s, "000000001", "Ada", "Lovelace")
	ref := submitBankAmendment(t, s, "BANKNOPE0009")
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), "")
	assertBankChangeConflict(t, rec, reasonBankVerificationRequired, bankVerificationRequiredDetail)
	assertTier3ChangesStillPending(t, s, app.Party)
}

func TestBankChangeConflictErrorHelpers(t *testing.T) {
	t.Parallel()
	err := bankChangeConflict(reasonReplacementBankRequired, bankVerificationRequiredDetail)
	if !errors.Is(err, domain.ErrConflict) || err.Error() != bankVerificationRequiredDetail {
		t.Fatalf("conflict error = %v, want conflict with detail %q", err, bankVerificationRequiredDetail)
	}
	var conflict *BankChangeConflictError
	if !errors.As(err, &conflict) || conflict.Reason() != reasonReplacementBankRequired ||
		conflict.Detail() != bankVerificationRequiredDetail {
		t.Fatalf("conflict error details = %+v", conflict)
	}
	if hasBankVerificationHold(nil) || hasBankVerificationHold([]string{HoldPossibleMatch}) ||
		!hasBankVerificationHold([]string{"bank_verification_pending"}) {
		t.Fatal("bank verification hold detection mismatch")
	}
}
