package registration

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestE13gRegistrationCannotReassignTerminalTIN(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ ground, kind, proof string }{
		{GroundClosure, "individual", ProofClosureEvidence},
		{GroundDissolution, "organisation", ProofDissolutionEvidence},
	} {
		t.Run(tc.ground, func(t *testing.T) {
			t.Parallel()
			s := newTestServerWith(t, WithGroundVerificationAdapter(e4eNotFoundStub()))
			tin := e4eSeedCallerFlagParty(t, s, tc.kind)
			today := fixedInstant.Format("2006-01-02")
			proposal := proposeWithVerification(t, s, tin, TaxpayerStatusDeregistered, "CLOSE-713", today, map[string]any{"ground": tc.ground, "event_date": today})
			assertStatus(t, proposal, http.StatusOK)
			ref := decodeTaxpayerStatusRequest(t, proposal).Reference
			evidence := e4eEvidenceBody(t, tc.ground, map[string]any{"kind": tc.proof, "reference": "CERT-713", "issuer": "Register", "issue_date": today})
			assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, deregistrationVerificationPath(tin, ref), evidence, ""), http.StatusOK)
			assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, taxpayerStatusDecisionPath(tin, ref, "approve"), actionBody(t, 1, "verified"), ""), http.StatusOK)
			// Simulate an imported reservation ahead of the allocator.
			if _, err := s.store.Exec(t.Context(), "UPDATE tin_sequence SET next_serial=1"); err != nil {
				t.Fatal(err)
			}
			s.addCivilRecord("000000713", "Emi Lake")
			draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000713", "Emi", "Lake"))
			assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
			approve := func() *httptest.ResponseRecorder {
				return s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
			}
			rec := approve()
			assertStatus(t, rec, http.StatusConflict)
			if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/tin"); !ok || issue.Reason != "ERR_TIN_REUSE_FORBIDDEN" {
				t.Fatal(rec.Body.String())
			}
			for _, private := range []string{tin, ref, "deregistered", tc.ground} {
				if strings.Contains(rec.Body.String(), private) {
					t.Error("response exposed reserved record")
				}
			}
			r9cAssertCount(t, s, "SELECT count(*) FROM party", 1, "unchanged parties")
			r9cAssertCount(t, s, "SELECT count(*) FROM audit_record WHERE action='refusal' AND reason='ERR_TIN_REUSE_FORBIDDEN'", 1, "audited refusal")
			r9cAssertCount(t, s, "SELECT count(*) FROM taxpayer", 1, "unchanged assignments")
			r9cAssertCount(t, s, "SELECT count(*) FROM taxpayer WHERE tin=$1 AND status='deregistered' AND closure_request=$2", 1, "reserved TIN", tin, ref)
			assertStatus(t, approve(), http.StatusOK)
		})
	}
}
