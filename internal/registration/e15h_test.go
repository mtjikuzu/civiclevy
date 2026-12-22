package registration

import (
	"net/http"
	"testing"
)

const dualReviewer = "type-dual"

func vatReview(t *testing.T) (*testServer, string, string) {
	t.Helper()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000081", "Kira", "Kilo", "500000.00", []any{})
	startPolicy(t, s, "vat").ReviewChain = []string{"checker", "supervisor"}
	tin := app.Taxpayer.TIN
	batch := createLaterTypeBatch(t, s, tokenOwner, tin, map[string]any{"type": "vat", "requested_start": fixedInstant.AddDate(0, 0, 30).Format(isoDateLayout)})
	return s, tin, batch.Registrations[0].Reference
}

func TestE15hDistinctPrincipalPerTier(t *testing.T) {
	t.Parallel()
	s, tin, ref := vatReview(t)
	path := typeActionPath(tin, ref, "approve")
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, path, approveBody(t, 1), ""), 403)
	first := s.request(t, dualReviewer, http.MethodPost, path, approveBody(t, 1), "tier-one")
	assertStatus(t, first, 200)
	assertStatus(t, s.request(t, dualReviewer, http.MethodPost, path, approveBody(t, 1), "tier-one"), 200)
	if reg := decodeTypeRegistration(t, first); reg.State != TypeRegistrationStatePending || reg.FIN != "" {
		t.Fatalf("first tier = %+v", reg)
	}
	assertStatus(t, s.request(t, dualReviewer, http.MethodPost, path, approveBody(t, 1), ""), 403)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path, approveBody(t, 1), ""), 403)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, path, approveBody(t, 1), ""), 200)
	if n := scalarInt(t, s.store, "SELECT count(DISTINCT principal) FROM type_review_decision WHERE registration=$1", ref); n != 2 {
		t.Fatalf("reviewers = %d", n)
	}
}

func TestE15hPinnedChainAfterPackEdit(t *testing.T) {
	t.Parallel()
	s, tin, ref := vatReview(t)
	for i := range s.pack.Taxes.Types {
		s.pack.Taxes.Types[i].ReviewChain = []string{"supervisor"}
	}
	s.pack.Edition = "EXAMPLE-2"
	path := typeActionPath(tin, ref, "approve")
	rec := s.request(t, tokenCheckerA, http.MethodPost, path, approveBody(t, 1), "")
	assertStatus(t, rec, 200)
	if decodeTypeRegistration(t, rec).State != TypeRegistrationStatePending {
		t.Fatal("skipped supervisor")
	}
	reject := typeActionPath(tin, ref, "reject")
	body := actionBody(t, 1, "insufficient justification")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, reject, body, ""), 403)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, reject, body, ""), 200)
	if got := scalarString(t, s.store, "SELECT decision FROM type_review_decision WHERE registration=$1 AND tier=2", ref); got != DecisionRejected {
		t.Fatal(got)
	}
}

func TestE15hLegalHoldBlocksSupervisorUntilAdvice(t *testing.T) {
	t.Parallel()
	s, tin, ref := vatReview(t)
	path := typeActionPath(tin, ref, "approve")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path, approveBody(t, 1), ""), 200)
	hold := typeActionPath(tin, ref, "legal-referrals")
	question := `{"revision":1,"question":"Does the exemption apply?"}`
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, hold, question, ""), 403)
	assertStatus(t, s.request(t, tokenSupervisorB, http.MethodPost, hold, question, ""), 404)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, hold, `{"revision":2,"question":"Stale"}`, ""), 409)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, hold, `{"revision":1}`, ""), 422)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, hold, question, ""), 200)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, hold, question, ""), 409)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, path, approveBody(t, 1), ""), 409)
	queue := func() []LegalReferral {
		rec := s.request(t, tokenLegalOfficer, http.MethodGet, "/api/v1/legal-referrals/review-queue", "", "")
		assertStatus(t, rec, 200)
		return decodeLegalQueue(t, rec.Body.Bytes())
	}
	items := queue()
	if len(items) != 1 || items[0].Registration != ref {
		t.Fatalf("queue = %+v", items)
	}
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, withdrawalURL(items[0]), actionBody(t, 1, "skip advice"), ""), 409)
	opinion := legalOpinionPath(items[0].Reference)
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, opinion, `{"opinion":"yes"}`, ""), 422)
	body := mustJSON(t, map[string]any{"opinion": "Exemption does not apply.", "evidence_references": []string{turnoverProof}, "attachment_digests": map[string]string{turnoverProof: legalDigest}})
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, opinion, body, ""), 200)
	assertStatus(t, s.request(t, tokenLegalOfficer, http.MethodPost, opinion, body, ""), 409)
	if len(queue()) != 0 {
		t.Fatal("answered referral still queued")
	}
	if n := scalarInt(t, s.store, `SELECT count(*) FROM domain_events_outbox WHERE data->>'action'='legal_advice_returned' AND data->>'recipient'='principal-supervisor-a'`); n != 1 {
		t.Fatalf("notices = %d", n)
	}
	rec := s.request(t, tokenSupervisor, http.MethodPost, path, approveBody(t, 1), "")
	assertStatus(t, rec, 200)
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, hold, question, ""), 409)
	if decodeTypeRegistration(t, rec).State != TypeRegistrationStateApproved {
		t.Fatal("missing final approval")
	}
}

func TestE15hDatabaseProtectsPinnedOrderAndIndependence(t *testing.T) {
	t.Parallel()
	s, tin, ref := vatReview(t)
	const insert = `INSERT INTO type_review_decision(registration,tier,reviewer_role,principal,decision,reason,recorded_at)
 VALUES($1,$2,$3,$4,'approved','', $5)`
	if _, err := s.store.Exec(t.Context(), `UPDATE type_registration SET review_chain=ARRAY['checker'] WHERE reference=$1`, ref); err == nil {
		t.Fatal("rewrote pinned chain")
	}
	if _, err := s.store.Exec(t.Context(), insert, ref, 2, "supervisor", "reviewer", fixedInstant); err == nil {
		t.Fatal("skipped first tier")
	}
	if _, err := s.store.Exec(t.Context(), insert, ref, 1, "checker", "principal-owner", fixedInstant); err == nil {
		t.Fatal("requester approved")
	}
	assertStatus(t, s.request(t, dualReviewer, http.MethodPost, typeActionPath(tin, ref, "approve"), approveBody(t, 1), ""), 200)
	if _, err := s.store.Exec(t.Context(), insert, ref, 2, "supervisor", "principal-dual-reviewer", fixedInstant); err == nil {
		t.Fatal("same reviewer decided twice")
	}
	if _, err := s.store.Exec(t.Context(), `DELETE FROM type_review_decision WHERE registration=$1`, ref); err == nil {
		t.Fatal("deleted tier history")
	}
}

func TestE15hCompulsoryOnboardingCannotBypassConfiguredReview(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	startPolicy(t, s, "vat").ReviewChain = []string{"checker", "supervisor"}
	app := e6aSubmittedCompulsoryApp(t, s, tokenMakerA, "000000002")
	rec := s.request(t, tokenSupervisor, http.MethodPost, approvePath(app.Reference), approveBody(t, 1), "")
	assertStatus(t, rec, 200)
	approved := decodeApp(t, rec)
	ref := scalarString(t, s.store, `SELECT reference FROM type_registration WHERE taxpayer=$1 AND type='vat' AND state='pending'`, approved.TaxpayerRef)
	path := typeActionPath(approved.Taxpayer.TIN, ref, "approve")
	assertStatus(t, s.request(t, tokenSupervisor, http.MethodPost, path, approveBody(t, 1), ""), 403)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path, approveBody(t, 1), ""), 200)
	rec = s.request(t, tokenSupervisor, http.MethodPost, path, approveBody(t, 1), "")
	assertStatus(t, rec, 200)
	if decodeTypeRegistration(t, rec).State != TypeRegistrationStateActive {
		t.Fatal("missing compulsory activation")
	}
}
