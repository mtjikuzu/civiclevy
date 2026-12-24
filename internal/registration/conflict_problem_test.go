package registration

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type conflictRouteCase struct {
	name    string
	pointer string
	reason  domain.Code
	run     func(t *testing.T) *httptest.ResponseRecorder
}

func TestConflictProblemsNameRuleThroughRoutes(t *testing.T) {
	t.Parallel()
	cases := []conflictRouteCase{
		{"party stale revision", "/revision", domain.ReasonStaleRevision, conflictPartyDraftStale},
		{"party application already open", "/application", domain.ReasonApplicationAlreadyOpen, conflictPartyApplicationOpen},
		{"registration stale revision", "/revision", domain.ReasonStaleRevision, conflictRegistrationSubmitStale},
		{"idempotency key reused", "/idempotency_key", domain.ReasonIdempotencyKeyConflict, conflictIdempotencyKeyReuse},
		{"maintenance request open", "/open_request", domain.ReasonOpenMaintenanceRequest, conflictMaintenanceRequestOpen},
		{"reservation conflict", "/active_reservation", domain.ReasonReservationConflict, conflictReservationHeld},
		{"duplicate hold", "/holds", domain.ReasonDuplicateHold, conflictDuplicateHold},
		{"bank account in use", "/profile/bank_reference", domain.ReasonBankAccountInUse, conflictBankAccountInUse},
		{"bank confirmation required", "/bank_confirmation_reference", domain.ReasonBankConfirmationRequired, conflictBankConfirmationRequired},
		{"closure already pending", "/request", domain.ReasonClosureAlreadyPending, conflictClosureAlreadyPending},
		{"closure confirmation required", "/review_state", domain.ReasonConfirmationRequired, conflictClosureConfirmationRequired},
		{"closure paused", "/review_state", domain.ReasonClosurePaused, conflictClosurePaused},
		{"closure review state", "/review_state", domain.ReasonClosureReviewState, conflictClosureReviewState},
		{"tax type already reserved", "/tax_type", domain.ReasonTypeAlreadyReserved, conflictTaxTypeReserved},
		{"mandate already exists", "/mandate", domain.ReasonMandateAlreadyExists, conflictMandateAlreadyExists},
		{"transfer segment unchanged", "/segment", domain.ReasonTransferSegmentUnchanged, conflictSegmentUnchanged},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertConflictRouteCase(t, tc)
		})
	}
}

func assertConflictRouteCase(t *testing.T, tc conflictRouteCase) {
	t.Helper()
	rec := tc.run(t)
	assertConflictProblem(t, rec, tc.pointer, tc.reason)
}

func assertConflictProblem(t *testing.T, rec *httptest.ResponseRecorder, pointer string, reason domain.Code) {
	t.Helper()
	assertStatus(t, rec, http.StatusConflict)
	problem := decodeProblem(t, rec)
	if strings.TrimSpace(problem.Detail) == "" || len(problem.Errors) != 1 {
		t.Fatalf("conflict problem = %+v", problem)
	}
	issue := problem.Errors[0]
	if issue.Pointer != pointer || issue.Reason != string(reason) || strings.TrimSpace(issue.Detail) == "" {
		t.Fatalf("conflict issue = %+v, want %s %s with safe detail", issue, pointer, reason)
	}
}

func conflictPartyDraftStale(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	body := mustJSON(t, map[string]any{"revision": 2, "profile": validIndividual()})
	return s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+draft.Reference, body, "")
}

func conflictPartyApplicationOpen(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	s := newTestServer(t)
	createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	body := createBody(t, "individual", "full", validIndividual())
	return s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", body, "")
}

func conflictRegistrationSubmitStale(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	return submitDraft(t, s, tokenOwner, draft.Reference, 2, "")
}

func conflictIdempotencyKeyReuse(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	s := newTestServer(t)
	first := createBody(t, "individual", "full", validIndividual())
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", first, "conflict-key"), http.StatusCreated)
	changed := withAddress(individualWith("000000001", "Grace", "Lovelace"), "2 Changed Road")
	return s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createBody(t, "individual", "full", changed), "conflict-key")
}

func conflictMaintenanceRequestOpen(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	s := newTestServer(t)
	approveIndividual(t, s)
	e2mForceReview(s)
	first := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 First Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, first.Reference, 1, ""), http.StatusOK)
	second := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "3 Second Road"))
	return submitDraft(t, s, tokenOwner, second.Reference, 1, "")
}

func conflictReservationHeld(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	fx := newE4bFixture(t, "000000941", "Resa", "Hold")
	e4bProposeDeregistration(t, fx, "CONF-RES-1")
	body := mustJSON(t, map[string]any{"address": relocationAddress("HOME"), "reason": "move while closure pending"})
	return fx.s.request(t, tokenOwner, http.MethodPost, e5RelocationPath(fx.app.Taxpayer.TIN), body, "")
}

func conflictDuplicateHold(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	s := newTestServer(t)
	first := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000011", "Katherine", "Johnson"))
	assertStatus(t, submitDraft(t, s, tokenOwner, first.Reference, 1, ""), http.StatusOK)
	second := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000011", "Different", "Name"))
	held := submitDraft(t, s, tokenOther, second.Reference, 1, "")
	assertStatus(t, held, http.StatusOK)
	app := decodeApp(t, held)
	return s.request(t, tokenCheckerA, http.MethodPost, approvePath(app.Reference), approveBody(t, 1), "")
}

func conflictBankAccountInUse(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	s := newTestServer(t)
	app, _ := e3aActiveVAT(t, s, "000000001", "Ada", "Lovelace")
	insertRefundPayout(t, s, app.TaxpayerRef, "refund-before-removal", "pending")
	proposed := individualWith("000000001", "Ada", "Lovelace")
	proposed["annual_turnover"] = "500000.00"
	delete(proposed, "bank_reference")
	draft := createAmendment(t, s, proposed)
	body := mustJSON(t, map[string]any{
		"revision": 1, "step_up_proof": "step-up-proof-123", "evidence_references": []string{"BANKPROOF12345"},
	})
	return s.request(t, tokenOwner, http.MethodPost, submitPath(draft.Reference), body, "")
}

func conflictBankConfirmationRequired(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	s := newTestServer(t)
	approveIndividual(t, s)
	shared := withAddress(individualWith("000000009", "Grace", "Hopper"), "2 Shared Road")
	shared["bank_reference"] = "BANKREF12345"
	draft := createDraft(t, s, tokenOther, "individual", "full", shared)
	uploadProof(t, s, tokenOther, draft.Reference, 1, e2fBankConfirmToken, samplePDF)
	assertStatus(t, submitDraft(t, s, tokenOther, draft.Reference, 1, ""), http.StatusOK)
	candidate := scalarString(t, s.store, `SELECT candidate_reference FROM review_candidate WHERE application=$1 AND criterion='bank_reference_equal'`, draft.Reference)
	e12cResolve(t, s, draft.Reference, candidate, "Separate people confirmed")
	return s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), "")
}

func conflictClosureAlreadyPending(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	fx := newE4bFixture(t, "000000942", "Clio", "Pend")
	proposeOwnerClosure(t, fx)
	return fx.s.request(t, tokenOwner, http.MethodPost, ownerClosurePath(fx), ownerProposalBody, "")
}

func conflictClosureConfirmationRequired(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	fx := newE4bFixture(t, "000000943", "Cora", "Confirm")
	ref := proposeOwnerClosure(t, fx)
	path := taxpayerStatusDecisionPath(fx.app.Taxpayer.TIN, ref, "approve")
	return fx.s.request(t, tokenCheckerA, http.MethodPost, path, actionBody(t, 1, "confirmed closure"), "")
}

func conflictClosurePaused(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	fx := newE4cFixture(t, "000000944", "Pia", "Pause")
	req := e4cProposeDeregistration(t, fx, "CONF-PAUSE-1")
	path := taxpayerStatusDecisionPath(fx.app.Taxpayer.TIN, req.Reference, "")
	assertStatus(t, fx.s.request(t, tokenCheckerA, http.MethodPost, path+"send-back",
		actionBody(t, 1, "Please clarify"), ""), http.StatusOK)
	return fx.s.request(t, tokenCheckerA, http.MethodPost, path+"approve", actionBody(t, 1, "closure"), "")
}

func conflictClosureReviewState(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	fx := newE4cFixture(t, "000000945", "Rhea", "Review")
	req := e4cProposeDeregistration(t, fx, "CONF-REVIEW-1")
	path := taxpayerStatusDecisionPath(fx.app.Taxpayer.TIN, req.Reference, "")
	assertStatus(t, fx.s.request(t, tokenCheckerA, http.MethodPost, path+"send-back",
		actionBody(t, 1, "Please clarify"), ""), http.StatusOK)
	return fx.s.request(t, tokenCheckerA, http.MethodPost, path+"send-back",
		actionBody(t, 2, "Please clarify again"), "")
}

func conflictTaxTypeReserved(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	s := newTestServer(t)
	app, _ := e3aActiveVAT(t, s, "000000001", "Ada", "Lovelace")
	body := requestTaxTypesBody(t, []any{map[string]any{"type": "vat"}})
	return s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(app.Taxpayer.TIN), body, "")
}

func conflictMandateAlreadyExists(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	fx := e8bNewFixture(t, nil)
	fx.offer(t)
	body := mustJSON(t, map[string]any{
		"representative": fx.agent.Reference,
		"actions":        []string{"read_profile"},
		"tax_types":      []string{"vat"},
		"valid_from":     "2026-05-01",
		"valid_until":    "2026-07-01",
	})
	return fx.s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(fx.client.Taxpayer.TIN), body, "")
}

func conflictSegmentUnchanged(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	return s.request(t, tokenMakerA, http.MethodPost, e5SegmentPath(app.Taxpayer.TIN),
		`{"segment":"sme","reason":"review"}`, "")
}
