package registration

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestGetReadAccessAndNotFoundPaths(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := completeSubmittedIndividual(t, s)

	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/draft-absent", "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOther, http.MethodGet, "/api/v1/registrations/"+ref, "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodGet, "/api/v1/registrations/"+ref, "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodGet, "/api/v1/registrations/"+ref, "", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenAuditorA, http.MethodGet, "/api/v1/registrations/"+ref, "", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerB, http.MethodGet, "/api/v1/registrations/review-queue", "", ""), http.StatusOK)
}

func TestLightDraftCreationAndWithdrawal(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validIndividual()
	delete(profile, "annual_turnover")
	delete(profile, "employee_count")
	delete(profile, "expected_refund")
	delete(profile, "bank_reference")
	draft := createDraft(t, s, tokenOwner, "individual", "light", profile)
	if draft.Purpose != "light" {
		t.Fatalf("light draft purpose = %q", draft.Purpose)
	}
	rec := s.request(t, tokenOwner, http.MethodPost, withdrawPath(draft.Reference),
		actionBody(t, 1, "withdraw light draft"), "")
	assertStatus(t, rec, http.StatusOK)
	if decodeApp(t, rec).State != StateCancelled {
		t.Fatalf("light draft state after withdrawal = %q", decodeApp(t, rec).State)
	}
}

func TestCheckGateErrorsPropagateWithoutPartialWrites(t *testing.T) {
	t.Parallel()
	failGate := false
	s := newTestServerWith(t, WithCheckGate(CheckGateFunc(func(context.Context, pgx.Tx, CheckRequest) (CheckResult, error) {
		if failGate {
			return CheckResult{}, errors.New("gate unavailable")
		}
		return CheckResult{Clear: true}, nil
	})))

	s.addCivilRecord("000000001", "Gate Submit")
	submitDraftApp := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Gate", "Submit"))
	assertStatus(t, submitDraft(t, s, tokenOwner, submitDraftApp.Reference, 1, ""), http.StatusOK)

	gateFailDraft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000002", "Gate", "Failure"))
	failGate = true
	failedSubmit := submitDraft(t, s, tokenOwner, gateFailDraft.Reference, 1, "")
	assertStatus(t, failedSubmit, http.StatusInternalServerError)
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, gateFailDraft.Reference); got != StateDraft {
		t.Fatalf("state after gate failure on submit = %q, want draft", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM identity_record WHERE application = $1`, gateFailDraft.Reference); got != 0 {
		t.Fatalf("identity rows after gate failure on submit = %d, want 0", got)
	}

	failedApprove := s.request(t, tokenCheckerA, http.MethodPost, approvePath(submitDraftApp.Reference), approveBody(t, 1), "")
	assertStatus(t, failedApprove, http.StatusInternalServerError)
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, submitDraftApp.Reference); got != StateSubmitted {
		t.Fatalf("state after gate failure on approve = %q, want submitted", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 0 {
		t.Fatalf("taxpayer rows after gate failure on approve = %d, want 0", got)
	}
}
