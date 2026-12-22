package registration

import (
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"
)

func TestE4lSendBackWithoutReasonLeavesCaseUnchanged(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000931", "Ina", "Hill")
	req := e4cProposeDeregistration(t, fx, "RETURN-1")
	path := taxpayerStatusDecisionPath(fx.app.Taxpayer.TIN, req.Reference, "send-back")
	const query = "SELECT to_jsonb(r)::text FROM taxpayer_status_request r WHERE reference=$1"
	before := scalarString(t, fx.s.store, query, req.Reference)
	assertStatus(t, fx.s.request(t, tokenCheckerA, http.MethodPost, path, `{"revision":1,"reason":" "}`, ""), http.StatusUnprocessableEntity)
	if scalarString(t, fx.s.store, query, req.Reference) != before {
		t.Fatal("refusal changed case")
	}
}

func TestE4lDailySkipsHeldGatesUntilResubmission(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000932", "Eva", "Hill")
	req := e4cProposeDeregistration(t, fx, "HOLD-1")
	path := taxpayerStatusDecisionPath(fx.app.Taxpayer.TIN, req.Reference, "")
	assertStatus(t, fx.s.request(t, tokenMakerA, http.MethodPost, path+"hold", `{"revision":1,"reason":"Awaiting applicant"}`, ""), http.StatusOK)
	fx.open.SeedOpenCase(OpenCase{Reference: "audit-1", TaxType: "vat", Kind: "audit", State: "open"})
	fx.clock.Set(fx.clock.Now().Add(24 * time.Hour))
	e4cRunDaily(t, fx, "held")
	if got := e4cTaskCount(t, fx, DeregistrationTaskDestinationAudit, DeregistrationTaskActionOpenCase); got != 0 {
		t.Fatalf("held tasks = %d", got)
	}
	assertStatus(t, fx.s.request(t, tokenMakerA, http.MethodPost, path+"resubmit", `{"revision":2}`, ""), http.StatusOK)
	if got := e4cTaskCount(t, fx, DeregistrationTaskDestinationAudit, DeregistrationTaskActionOpenCase); got != 1 {
		t.Fatalf("resubmitted tasks = %d", got)
	}
}

func TestE4lDuplicateWithUnknownSurvivorRefused(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000933", "Ava", "Hill")
	rec := proposeWithVerification(t, fx.s, fx.app.Taxpayer.TIN, TaxpayerStatusDeregistered, "DUP-1", "2026-06-18", map[string]any{"ground": "duplicate_record", "surviving_tin": "9999999999"})
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if scalarInt(t, fx.s.store, "SELECT count(*) FROM taxpayer_status_request") != 0 {
		t.Fatal("invalid proposal persisted")
	}
}

func TestE4lReturnedCaseKeepsReservationAndGates(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000934", "Mia", "Lake")
	req := e4cProposeDeregistration(t, fx, "BACK-1")
	path := taxpayerStatusDecisionPath(fx.app.Taxpayer.TIN, req.Reference, "")
	before := e4cClearance(t, fx, req.Reference)
	const body = `{"revision":1,"reason":"Please clarify"}`
	assertStatus(t, fx.s.request(t, tokenCheckerB, http.MethodPost, path+"send-back", body, ""), http.StatusNotFound)
	assertStatus(t, fx.s.request(t, tokenCheckerA, http.MethodPost, path+"send-back", body, "return-1"), http.StatusOK)
	assertStatus(t, fx.s.request(t, tokenCheckerA, http.MethodPost, path+"send-back", body, "return-1"), http.StatusOK)
	if scalarInt(t, fx.s.store, "SELECT count(*) FROM registration_reservation WHERE holder_id=$1", req.Reference) != 1 {
		t.Fatal("missing reservation")
	}
	if scalarInt(t, fx.s.store, "SELECT count(*) FROM history_record WHERE target=$1 AND reason='Please clarify'", req.Reference) != 1 {
		t.Fatal("missing return reason or duplicated history")
	}
	if !reflect.DeepEqual(before, e4cClearance(t, fx, req.Reference)) {
		t.Fatal("return changed clearance")
	}
	assertStatus(t, fx.s.request(t, tokenCheckerA, http.MethodPost, path+"approve", body, ""), http.StatusConflict)
	assertStatus(t, fx.s.request(t, tokenMakerA, http.MethodPost, path+"resubmit", body, ""), http.StatusConflict)
	assertStatus(t, fx.s.request(t, tokenMakerCheckerA, http.MethodPost, path+"hold", actionBody(t, 2, "wrong maker"), ""), http.StatusForbidden)
	assertStatus(t, fx.s.request(t, tokenMakerA, http.MethodPost, path+"hold", `{"revision":2}`, ""), http.StatusUnprocessableEntity)
	assertStatus(t, fx.s.request(t, tokenMakerA, http.MethodPost, path+"hold", actionBody(t, 2, "waiting"), ""), http.StatusOK)
	assertStatus(t, fx.s.request(t, tokenMakerA, http.MethodPost, path+"resubmit", `{"revision":3}`, ""), http.StatusOK)
	r4cAssertApprovedDeregistered(t, fx, "final", req.Reference, "complete")
	assertStatus(t, fx.s.request(t, tokenCheckerA, http.MethodPost, path+"send-back", actionBody(t, 4, "final"), ""), http.StatusConflict)
}

func TestE4lScopedAdministrativeReview(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000935", "Dora", "Vale", "500000.00", tirionE4fVATSelections()...)
	tin, reg := fx.app.Taxpayer.TIN, fx.active["vat"].Reference
	proposal := fx.s.request(t, tokenMakerCheckerA, http.MethodPost, typeStatusRequestsPath(tin, reg),
		proposeStatusBody(t, 1, TypeStatusProposalClose, "close account", map[string]any{
			"supporting_reference": "CLOSE-1", "event_date": e4gVATClosureDate,
			"verification": map[string]any{"ground": GroundAdministrativeClosure, "decision_reference": "DEC-1"}}), "")
	assertStatus(t, proposal, http.StatusOK)
	req := decodeTypeStatusRequest(t, proposal)
	path := typeStatusDecisionPath(tin, reg, req.Reference, "")
	const body = `{"revision":1,"reason":"correct decision"}`
	assertStatus(t, fx.s.request(t, tokenMakerCheckerA, http.MethodPost, path+"send-back", body, ""), http.StatusForbidden)
	assertStatus(t, fx.s.request(t, tokenCheckerA, http.MethodPost, taxpayerStatusDecisionPath(tin, req.Reference, "send-back"), body, ""), http.StatusNotFound)
	assertStatus(t, fx.s.request(t, tokenCheckerA, http.MethodPost, path+"send-back", body, ""), http.StatusOK)
	assertStatus(t, fx.s.request(t, tokenCheckerA, http.MethodPost, path+"approve", body, ""), http.StatusConflict)
	rec := fx.s.request(t, tokenMakerCheckerA, http.MethodPost, path+"verification", `{"decision_reference":"DEC-2"}`, "")
	assertStatus(t, rec, http.StatusOK)
	if got := decodeDeregistrationVerification(t, rec); got.DecisionReference != "DEC-2" || got.AdapterStatus != "" || got.Outcome != VerificationOutcomeConfirmed {
		t.Fatalf("verification = %+v", got)
	}
	assertStatus(t, fx.s.request(t, tokenMakerCheckerA, http.MethodPost, path+"resubmit", `{"revision":2}`, ""), http.StatusOK)
	assertStatus(t, fx.s.request(t, tokenCheckerA, http.MethodPost, path+"approve", body, ""), http.StatusOK)
	assertStatus(t, fx.s.request(t, tokenMakerCheckerA, http.MethodPost, path+"hold", actionBody(t, 3, "final"), ""), http.StatusConflict)
}

func TestE4lLocalGroundsRequireDistinctSurvivorOrDecision(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000936", "Fay", "Pond")
	tin := fx.app.Taxpayer.TIN
	for _, fields := range []map[string]any{
		{"ground": GroundDuplicateRecord},
		{"ground": GroundDuplicateRecord, "surviving_tin": tin},
		{"ground": GroundAdministrativeClosure, "decision_reference": " "},
		{"ground": GroundAdministrativeClosure, "decision_reference": "DEC-3", "surviving_tin": tin},
		{"ground": GroundClosure, "decision_reference": "DEC-4"},
	} {
		assertStatus(t, proposeWithVerification(t, fx.s, tin, TaxpayerStatusDeregistered, "LOCAL-1", e4gVATClosureDate, fields), http.StatusUnprocessableEntity)
	}
	survivor := approveBusiness(t, fx.s, "000000937", "Bob", "Ridge", "500000.00", []any{})
	rec := proposeWithVerification(t, fx.s, tin, TaxpayerStatusDeregistered, "DUP-2", e4gVATClosureDate, map[string]any{"ground": GroundDuplicateRecord, "surviving_tin": survivor.Taxpayer.TIN})
	assertStatus(t, rec, http.StatusOK)
	req := decodeTaxpayerStatusRequest(t, rec)
	read := fx.s.request(t, tokenMakerA, http.MethodGet, deregistrationVerificationPath(tin, req.Reference), "", "")
	assertStatus(t, read, http.StatusOK)
	if got := decodeDeregistrationVerification(t, read); got.SurvivingTIN != survivor.Taxpayer.TIN || got.AdapterStatus != "" || got.Outcome != VerificationOutcomeConfirmed {
		t.Fatalf("duplicate verification = %+v", got)
	}
	r4cAssertApprovedDeregistered(t, fx, "close-dup", req.Reference, "verified")
	if scalarString(t, fx.s.store, "SELECT status FROM taxpayer WHERE tin=$1", survivor.Taxpayer.TIN) != TaxpayerStatusActive {
		t.Fatal("surviving taxpayer changed")
	}
}

func TestE4lReviewTransitions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ state, action, want string }{
		{reviewPending, sendBackClosure, reviewReturned},
		{reviewPending, holdClosure, reviewHeld},
		{reviewPending, resubmitClosure, ""},
		{reviewReturned, sendBackClosure, ""},
		{reviewReturned, holdClosure, reviewHeld},
		{reviewReturned, resubmitClosure, reviewPending},
		{reviewHeld, sendBackClosure, ""},
		{reviewHeld, holdClosure, ""},
		{reviewHeld, resubmitClosure, reviewPending},
	} {
		current := ClosureReview{ReviewState: tc.state, ReviewRevision: 1}
		next, err := current.transition(tc.action, ReasonRequest{Revision: &current.ReviewRevision, Reason: stringPtr("applicant reply")})
		if tc.want == "" {
			if !errors.Is(err, ErrStateConflict) {
				t.Errorf("%s from %s = %v, want conflict", tc.action, tc.state, err)
			}
			continue
		}
		if err != nil || next.ReviewState != tc.want || next.ReviewRevision != 2 {
			t.Errorf("%s from %s = %+v, %v", tc.action, tc.state, next, err)
		}
	}
}

func TestE4lOwnerCaseReturnsToConfirmingOfficer(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000938", "Lana", "Wood")
	ref := proposeOwnerClosure(t, fx)
	path := taxpayerStatusDecisionPath(fx.app.Taxpayer.TIN, ref, "")
	body := actionBody(t, 1, "confirm proof")
	assertStatus(t, fx.s.request(t, tokenCheckerA, http.MethodPost, path+"send-back", body, ""), http.StatusConflict)
	assertStatus(t, fx.s.request(t, tokenMakerCheckerA, http.MethodPost, path+"verification", mustJSON(t, documentaryClosureVerification("DOC-1", e4gVATClosureDate)), ""), http.StatusOK)
	assertStatus(t, fx.s.request(t, tokenMakerCheckerA, http.MethodPost, path+"send-back", body, ""), http.StatusForbidden)
	assertStatus(t, fx.s.request(t, tokenCheckerA, http.MethodPost, path+"send-back", body, ""), http.StatusOK)
	assertStatus(t, fx.s.request(t, tokenMakerCheckerA, http.MethodPost, path+"hold", actionBody(t, 2, "awaiting owner"), ""), http.StatusOK)
	assertStatus(t, fx.s.request(t, tokenMakerCheckerA, http.MethodPost, path+"resubmit", `{"revision":3}`, ""), http.StatusOK)
}
