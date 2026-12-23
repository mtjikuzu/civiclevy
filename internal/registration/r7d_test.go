package registration

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type mutableClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *mutableClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *mutableClock) Set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

func useMutableClock(t *testing.T, s *testServer) *mutableClock {
	t.Helper()
	mc := &mutableClock{at: fixedInstant}
	s.svc.clock = mc
	s.svc.audit = audit.NewWriter(mc)
	s.writer = audit.NewWriter(mc)
	return mc
}

func typeStatusRequestsPath(tin, reference string) string {
	return typeActionPath(tin, reference, "status-requests")
}

func typeStatusDecisionPath(tin, reference, request, action string) string {
	return typeActionPath(tin, reference, "status-requests") + "/" + request + "/" + action
}

func proposeStatusBody(t *testing.T, revision int, proposed, reason string, extra map[string]any) string {
	t.Helper()
	body := map[string]any{
		"revision": revision, "proposed_state": proposed, "reason": reason,
	}
	for key, value := range extra {
		body[key] = value
	}
	return mustJSON(t, body)
}

func decodeTypeStatusRequest(t *testing.T, rec *httptest.ResponseRecorder) TypeStatusRequest {
	t.Helper()
	var req TypeStatusRequest
	if err := json.Unmarshal(rec.Body.Bytes(), &req); err != nil {
		t.Fatalf("decode type status request body %q: %v", rec.Body.String(), err)
	}
	return req
}

func activateTypes(t *testing.T, s *testServer, tin, day string, types ...string) map[string]TypeRegistration {
	t.Helper()
	selections := make([]map[string]any, 0, len(types))
	for _, code := range types {
		selections = append(selections, map[string]any{"type": code, "requested_start": day})
	}
	batch := createLaterTypeBatch(t, s, tokenOwner, tin, selections...)
	out := make(map[string]TypeRegistration, len(batch.Registrations))
	for _, reg := range batch.Registrations {
		approve := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, reg.Reference, "approve"),
			approveBody(t, 1), "")
		assertStatus(t, approve, http.StatusOK)
		approved := decodeTypeRegistration(t, approve)
		if approved.State != TypeRegistrationStateActive {
			t.Fatalf("activated type %s = %+v", approved.Type, approved)
		}
		out[approved.Type] = approved
	}
	return out
}

func proposeAndApproveStatus(t *testing.T, s *testServer, tin, reference, proposed, reason string, extra map[string]any) TypeRegistration {
	t.Helper()
	if proposed == TypeStatusProposalClose {
		cloned := make(map[string]any, len(extra)+1)
		for key, value := range extra {
			cloned[key] = value
		}
		if _, ok := cloned["verification"]; !ok {
			supporting, _ := cloned["supporting_reference"].(string)
			eventDate, _ := cloned["event_date"].(string)
			cloned["verification"] = documentaryClosureVerification(supporting, eventDate)
		}
		extra = cloned
		// Accounting confirms a zero balance today so the closure clearance can pass.
		seedZeroBalances(t, s, reference)
	}
	propose := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, reference),
		proposeStatusBody(t, 1, proposed, reason, extra), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTypeStatusRequest(t, propose)
	if statusReq.DecisionState != TypeStatusRequestPending {
		t.Fatalf("proposed status = %+v", statusReq)
	}
	approve := s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(tin, reference, statusReq.Reference, "approve"),
		actionBody(t, 1, "decision: "+reason), "")
	assertStatus(t, approve, http.StatusOK)
	reg := decodeTypeRegistration(t, approve)
	if proposed == TypeStatusProposalSuspended {
		completeSuspensionClearance(t, s, requireSuspensionCaseReference(t, reg))
		return loadTypeRegistrationByRef(t, s, tin, reference)
	}
	return reg
}

func r7dMembershipAt(t *testing.T, s *testServer, tin, date string) []TypeRegistration {
	t.Helper()
	return decodeTypeRegistrations(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/membership?date="+date, "", ""))
}

func r7dProposeSuspension(t *testing.T, s *testServer, tin string, vat TypeRegistration) TypeStatusRequest {
	t.Helper()
	propose := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "recorded compliance grounds", nil), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTypeStatusRequest(t, propose)
	if statusReq.Reference == "" || statusReq.Registration != vat.Reference ||
		statusReq.PreviousState != TypeRegistrationStateActive ||
		statusReq.ProposedState != TypeStatusProposalSuspended ||
		statusReq.Maker != "principal-maker-a" || statusReq.DecisionState != TypeStatusRequestPending ||
		statusReq.Reason != "recorded compliance grounds" {
		t.Fatalf("suspension proposal = %+v", statusReq)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("state after proposal = %q, want active", got)
	}
	return statusReq
}

func r7dApproveSuspension(t *testing.T, s *testServer, tin string, vat TypeRegistration, statusReq TypeStatusRequest) {
	t.Helper()
	decisionPath := typeStatusDecisionPath(tin, vat.Reference, statusReq.Reference, "approve")
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, decisionPath,
		actionBody(t, 1, "maker cannot decide"), ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerB, http.MethodPost, decisionPath,
		actionBody(t, 1, "wrong office"), ""), http.StatusNotFound)
	approve := s.request(t, tokenCheckerA, http.MethodPost, decisionPath,
		actionBody(t, 1, "grounds verified"), "")
	assertStatus(t, approve, http.StatusOK)
	openCase := decodeTypeRegistration(t, approve)
	if openCase.State != TypeRegistrationStateActive {
		t.Fatalf("approved request before clearance = %+v, want active pending case", openCase)
	}
	completeSuspensionClearance(t, s, requireSuspensionCaseReference(t, openCase))
}

func r7dAssertSuspendedRecorded(t *testing.T, s *testServer, tin, vatRef string) {
	t.Helper()
	suspended := loadTypeRegistrationByRef(t, s, tin, vatRef)
	if suspended.State != TypeRegistrationStateSuspended || suspended.EffectiveEnd != "" {
		t.Fatalf("suspended registration = %+v", suspended)
	}
	if len(suspended.StatusRequests) != 1 ||
		suspended.StatusRequests[0].DecisionState != TypeStatusRequestApproved ||
		suspended.StatusRequests[0].DecidedBy != "principal-checker-a" ||
		suspended.StatusRequests[0].DecisionReason != "grounds verified" {
		t.Fatalf("decided status requests = %+v", suspended.StatusRequests)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration_decision WHERE target = $1 AND action = 'suspended' AND actor = 'principal-e3b-final-checker'`,
		vatRef); got != 1 {
		t.Fatalf("suspended decision rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'type_registration_suspended'`,
		vatRef); got != 1 {
		t.Fatalf("suspended history rows = %d, want 1", got)
	}
}

func r7dAssertSiblingStaysEligible(t *testing.T, s *testServer, tin, today, siblingRef string) {
	t.Helper()
	// The sibling remains eligible (active membership) while the suspended type
	// is shown with its own state for the day.
	members := r7dMembershipAt(t, s, tin, today)
	states := map[string]string{}
	for _, reg := range members {
		states[reg.Type] = reg.State
	}
	if states["income_tax"] != TypeRegistrationStateActive ||
		states["vat"] != TypeRegistrationStateSuspended || len(members) != 2 {
		t.Fatalf("membership states after suspension = %v (%+v)", states, members)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, siblingRef); got != TypeRegistrationStateActive {
		t.Fatalf("sibling state = %q, want active", got)
	}
}

func r7dAssertSuspendedStillReserves(t *testing.T, s *testServer, tin, taxpayerRef, today string) {
	t.Helper()
	// Suspended still reserves the type for duplicate prevention.
	duplicateRec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin),
		requestTaxTypesBody(t, []any{map[string]any{"type": "vat", "requested_start": today}}), "")
	assertStatus(t, duplicateRec, http.StatusConflict)
	if got := scalarString(t, s.store,
		`SELECT state FROM type_registration WHERE taxpayer = $1 AND type = 'vat'`, taxpayerRef); got != TypeRegistrationStateSuspended {
		t.Fatalf("vat state after duplicate attempt = %q, want suspended", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND type = 'vat'`, taxpayerRef); got != 1 {
		t.Fatalf("vat rows after duplicate attempt = %d, want 1", got)
	}
}

func TestR7dSuspendOneOfTwoActiveTypesKeepsSiblingEligibleAndPreventsDuplication(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000091", "Sara", "Sierra", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s, tin, today, "vat", "income_tax")
	vat := active["vat"]
	sibling := active["income_tax"]

	statusReq := r7dProposeSuspension(t, s, tin, vat)
	r7dApproveSuspension(t, s, tin, vat, statusReq)
	r7dAssertSuspendedRecorded(t, s, tin, vat.Reference)
	r7dAssertSiblingStaysEligible(t, s, tin, today, sibling.Reference)
	r7dAssertSuspendedStillReserves(t, s, tin, app.TaxpayerRef, today)
}

func r7dReactivateCured(t *testing.T, s *testServer, tin, vatRef string, day func(int) string) {
	t.Helper()
	reactivateProposal := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, vatRef),
		proposeStatusBody(t, 1, TypeStatusProposalReactivate, "suspension cured",
			map[string]any{"supporting_reference": "CURE-2026-01", "event_date": day(1)}), "")
	assertStatus(t, reactivateProposal, http.StatusOK)
	reactivateReq := decodeTypeStatusRequest(t, reactivateProposal)
	reactivate := s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(tin, vatRef, reactivateReq.Reference, "approve"),
		actionBody(t, 1, "cure verified"), "")
	assertStatus(t, reactivate, http.StatusOK)
	reactivated := decodeTypeRegistration(t, reactivate)
	if reactivated.State != TypeRegistrationStateActive || reactivated.EffectiveStart != day(0) ||
		reactivated.EffectiveEnd != "" {
		t.Fatalf("reactivated registration = %+v", reactivated)
	}

	membersDay1 := r7dMembershipAt(t, s, tin, day(1))
	if len(membersDay1) != 1 || membersDay1[0].State != TypeRegistrationStateSuspended {
		t.Fatalf("membership during suspension = %+v, want suspended", membersDay1)
	}
	membersDay2 := r7dMembershipAt(t, s, tin, day(2))
	if len(membersDay2) != 1 || membersDay2[0].State != TypeRegistrationStateActive {
		t.Fatalf("membership after reactivation = %+v, want active", membersDay2)
	}
}

func r7dAssertExclusiveEnd(t *testing.T, s *testServer, tin, vatRef string, day func(int) string) {
	t.Helper()
	// Exclusive end: the closure day and later exclude the closed interval,
	// while earlier historical days still show the membership.
	if members := r7dMembershipAt(t, s, tin, day(5)); len(members) != 0 {
		t.Fatalf("membership on exclusive end day = %+v, want none", members)
	}
	if members := r7dMembershipAt(t, s, tin, day(4)); len(members) != 1 ||
		members[0].Reference != vatRef || members[0].State != TypeRegistrationStateActive {
		t.Fatalf("membership before closure = %+v, want active vat", members)
	}
	if members := r7dMembershipAt(t, s, tin, day(0)); len(members) != 1 {
		t.Fatalf("historical membership on activation day = %+v, want 1", members)
	}
}

func r7dAssertNonOverlappingRequest(t *testing.T, s *testServer, tin, taxpayerRef, vatRef string, day func(int) string) {
	t.Helper()
	// A later request starting at the exclusive end is non-overlapping and allowed.
	later := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": day(5)})
	if len(later.Registrations) != 1 || later.Registrations[0].Reference == vatRef ||
		later.Registrations[0].State != TypeRegistrationStatePending ||
		later.Registrations[0].RequestedStart != day(5) {
		t.Fatalf("later non-overlapping request = %+v", later)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND type = 'vat'`, taxpayerRef); got != 2 {
		t.Fatalf("vat rows after later request = %d, want 2", got)
	}
}

func TestR7dCuredSuspensionReactivatedThenClosedExclusiveEndAndNonOverlappingRequest(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clock := useMutableClock(t, s)
	app := approveBusiness(t, s, "000000092", "Tara", "Tango", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	day0 := fixedInstant
	day := func(offset int) string { return day0.AddDate(0, 0, offset).Format("2006-01-02") }
	active := activateTypes(t, s, tin, day(0), "vat")
	vatRef := active["vat"].Reference

	suspended := proposeAndApproveStatus(t, s, tin, vatRef,
		TypeStatusProposalSuspended, "temporary suspension", nil)
	if suspended.State != TypeRegistrationStateSuspended {
		t.Fatalf("suspended registration = %+v", suspended)
	}

	clock.Set(day0.AddDate(0, 0, 2))
	r7dReactivateCured(t, s, tin, vatRef, day)

	clock.Set(day0.AddDate(0, 0, 5))
	closed := proposeAndApproveStatus(t, s, tin, vatRef,
		TypeStatusProposalClose, "cessation approved",
		map[string]any{"supporting_reference": "CEASE-2026-01", "event_date": day(5)})
	if closed.State != TypeRegistrationStateClosed || closed.EffectiveEnd != day(5) {
		t.Fatalf("closed registration = %+v", closed)
	}
	if got := scalarString(t, s.store,
		`SELECT state || ':' || to_char(effective_end, 'YYYY-MM-DD') FROM type_registration WHERE reference = $1`,
		vatRef); got != "closed:"+day(5) {
		t.Fatalf("closed row state:end = %q", got)
	}

	r7dAssertExclusiveEnd(t, s, tin, vatRef, day)
	r7dAssertNonOverlappingRequest(t, s, tin, app.TaxpayerRef, vatRef, day)
}

func TestR7dReasonedProposalsDecisionsAndValidation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000093", "Uma", "Uniform", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s, tin, today, "vat")
	ref := active["vat"].Reference

	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, TypeStatusProposalClose, "owner cannot close", nil), ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "checker cannot propose", nil), ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "other office", nil), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "", nil), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "   ", nil), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, "paused", "bad state", nil), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 99, TypeStatusProposalSuspended, "stale revision", nil), ""), http.StatusConflict)

	noEvidence := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, TypeStatusProposalClose, "no evidence", nil), "")
	assertStatus(t, noEvidence, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, noEvidence).Errors, "/supporting_reference"); !ok || issue.Reason != "missing" {
		t.Fatalf("missing supporting reference issues = %+v", noEvidence.Body.String())
	}
	future := fixedInstant.AddDate(0, 0, 1).Format("2006-01-02")
	futureRec := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, TypeStatusProposalClose, "future evidence",
			map[string]any{"supporting_reference": "CEASE", "event_date": future}), "")
	assertStatus(t, futureRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, futureRec).Errors, "/event_date"); !ok || issue.Reason != "future_date" {
		t.Fatalf("future event date issues = %+v", futureRec.Body.String())
	}

	propose := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "grounds recorded", nil), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTypeStatusRequest(t, propose)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "second pending", nil), ""), http.StatusConflict)

	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(tin, ref, statusReq.Reference, "reject"),
		actionBody(t, 1, ""), ""), http.StatusUnprocessableEntity)
	reject := s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(tin, ref, statusReq.Reference, "reject"),
		actionBody(t, 1, "insufficient grounds"), "")
	assertStatus(t, reject, http.StatusOK)
	rejected := decodeTypeRegistration(t, reject)
	if rejected.State != TypeRegistrationStateActive {
		t.Fatalf("state after rejected proposal = %+v", rejected)
	}
	if len(rejected.StatusRequests) != 1 ||
		rejected.StatusRequests[0].DecisionState != TypeStatusRequestRejected ||
		rejected.StatusRequests[0].DecisionReason != "insufficient grounds" {
		t.Fatalf("rejected status requests = %+v", rejected.StatusRequests)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration_decision WHERE target = $1 AND action = 'status_proposed'`, ref); got != 1 {
		t.Fatalf("proposal decision rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM type_registration_decision WHERE target = $1 AND action = 'status_rejected'`, ref); got != 1 {
		t.Fatalf("rejected decision rows = %d, want 1", got)
	}
	// A rejected proposal can be replaced by a fresh proposal.
	replacement := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "fresh grounds", nil), "")
	assertStatus(t, replacement, http.StatusOK)

	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND actor = 'principal-owner' AND target = $1 AND reason = 'forbidden'`,
		app.Party); got != 1 {
		t.Fatalf("owner proposal refusal audit rows = %d, want 1", got)
	}

	pendingBatch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "paye", "requested_start": today})
	pendingRef := pendingBatch.Registrations[0].Reference
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, pendingRef),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "cannot suspend pending", nil), ""), http.StatusConflict)

	if _, err := s.svc.ProposeTypeStatus(t.Context(), auth.Principal{}, "req-empty-status", tin, ref,
		TypeStatusProposalRequest{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor proposal error = %v, want forbidden", err)
	}
}

func TestR7dIndependentStatusDecisionsAndCuredReactivationEligibility(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000094", "Vera", "Victor", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s, tin, today, "paye", "vat")

	// A maker who is also a checker cannot decide their own status proposal.
	vat := active["vat"]
	selfProposal := s.request(t, tokenMakerCheckerA, http.MethodPost, typeStatusRequestsPath(tin, vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "grounds", nil), "")
	assertStatus(t, selfProposal, http.StatusOK)
	selfReq := decodeTypeStatusRequest(t, selfProposal)
	assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost,
		typeStatusDecisionPath(tin, vat.Reference, selfReq.Reference, "approve"),
		actionBody(t, 1, "self approval"), ""), http.StatusForbidden)
	vatApprove := s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(tin, vat.Reference, selfReq.Reference, "approve"),
		actionBody(t, 1, "independent approval"), "")
	assertStatus(t, vatApprove, http.StatusOK)
	approvedVAT := decodeTypeRegistration(t, vatApprove)
	if approvedVAT.State != TypeRegistrationStateActive {
		t.Fatalf("approved VAT before clearance = %+v, want active pending case", approvedVAT)
	}
	completeSuspensionClearance(t, s, requireSuspensionCaseReference(t, approvedVAT))
	if reg := loadTypeRegistrationByRef(t, s, tin, vat.Reference); reg.State != TypeRegistrationStateSuspended {
		t.Fatalf("independently approved VAT suspension = %+v", reg)
	}

	paye := active["paye"]
	suspendedPaye := proposeAndApproveStatus(t, s, tin, paye.Reference,
		TypeStatusProposalSuspended, "employer evidence pending", nil)
	if suspendedPaye.State != TypeRegistrationStateSuspended {
		t.Fatalf("suspended PAYE = %+v", suspendedPaye)
	}
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_profile_version
		 SET profile = jsonb_set(profile, '{employee_count}', '0'::jsonb)
		 WHERE party = $1 AND revision = 1`, app.Party); err != nil {
		t.Fatalf("remove employees from profile: %v", err)
	}
	reactivateProposal := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, paye.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalReactivate, "cure claimed",
			map[string]any{"supporting_reference": "CURE-PAYE-1", "event_date": today}), "")
	assertStatus(t, reactivateProposal, http.StatusOK)
	reactivateReq := decodeTypeStatusRequest(t, reactivateProposal)
	blocked := s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(tin, paye.Reference, reactivateReq.Reference, "approve"),
		actionBody(t, 1, "cure not enough"), "")
	assertStatus(t, blocked, http.StatusUnprocessableEntity)
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, paye.Reference); got != TypeRegistrationStateSuspended {
		t.Fatalf("PAYE state after failed reactivation = %q, want suspended", got)
	}
	if got := scalarString(t, s.store,
		`SELECT decision_state FROM type_registration_status_request WHERE reference = $1`, reactivateReq.Reference); got != TypeStatusRequestPending {
		t.Fatalf("reactivation request state after failed decision = %q, want pending", got)
	}

	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_profile_version
		 SET profile = jsonb_set(profile, '{employee_count}', '3'::jsonb)
		 WHERE party = $1 AND revision = 1`, app.Party); err != nil {
		t.Fatalf("restore employees to profile: %v", err)
	}
	restored := s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(tin, paye.Reference, reactivateReq.Reference, "approve"),
		actionBody(t, 1, "cure verified"), "")
	assertStatus(t, restored, http.StatusOK)
	reactivated := decodeTypeRegistration(t, restored)
	if reactivated.State != TypeRegistrationStateActive {
		t.Fatalf("reactivated PAYE = %+v", reactivated)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'type_registration_reactivated'`, paye.Reference); got != 1 {
		t.Fatalf("PAYE reactivation history rows = %d, want 1", got)
	}
	// Deciding an already-decided request is a conflict.
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(tin, paye.Reference, reactivateReq.Reference, "reject"),
		actionBody(t, 1, "late rejection"), ""), http.StatusConflict)
}

func TestR7dCancellationOfUnusedApprovalReleasesReservation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000095", "Wade", "Whiskey", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	future := fixedInstant.AddDate(0, 0, 10).Format("2006-01-02")
	batch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": future})
	ref := batch.Registrations[0].Reference
	approve := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "approve"),
		approveBody(t, 1), "")
	assertStatus(t, approve, http.StatusOK)
	if reg := decodeTypeRegistration(t, approve); reg.State != TypeRegistrationStateApproved {
		t.Fatalf("future approved VAT = %+v", reg)
	}

	propose := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, TypeStatusProposalCancel, "approved in error", nil), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTypeStatusRequest(t, propose)
	if statusReq.PreviousState != TypeRegistrationStateApproved ||
		statusReq.ProposedState != TypeStatusProposalCancel {
		t.Fatalf("cancellation proposal = %+v", statusReq)
	}
	cancel := s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(tin, ref, statusReq.Reference, "approve"),
		actionBody(t, 1, "cancellation confirmed"), "")
	assertStatus(t, cancel, http.StatusOK)
	cancelled := decodeTypeRegistration(t, cancel)
	if cancelled.State != TypeRegistrationStateCancelled {
		t.Fatalf("cancelled approval = %+v", cancelled)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'type_registration_withdrawn'`, ref); got != 1 {
		t.Fatalf("cancellation history rows = %d, want 1", got)
	}

	due := s.request(t, tokenService, http.MethodPost, "/api/v1/due-work",
		mustJSON(t, map[string]any{"date": future}), "")
	assertStatus(t, due, http.StatusOK)
	if res := decodeDueWork(t, due); res.ActivatedCount != 0 {
		t.Fatalf("due work after cancelled approval = %+v", res)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, ref); got != TypeRegistrationStateCancelled {
		t.Fatalf("cancelled row state after due work = %q", got)
	}

	fresh := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": future})
	if len(fresh.Registrations) != 1 || fresh.Registrations[0].Reference == ref {
		t.Fatalf("fresh request after cancelled approval = %+v", fresh)
	}
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "terminal", nil), ""), http.StatusConflict)
}

func TestR7dTopLevelStatusRoutesAndValidationEdges(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000097", "Yara", "Yankee", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s, tin, today, "vat", "income_tax")
	vat := active["vat"]
	income := active["income_tax"]

	propose := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "grounds", nil), "")
	assertStatus(t, propose, http.StatusOK)
	vatReq := decodeTypeStatusRequest(t, propose)
	approve := s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/type-status-requests/"+vatReq.Reference+"/approve",
		actionBody(t, 1, "top-level approval"), "")
	assertStatus(t, approve, http.StatusOK)
	approvedTopLevel := decodeTypeRegistration(t, approve)
	if approvedTopLevel.State != TypeRegistrationStateActive {
		t.Fatalf("top-level approved status before clearance = %+v, want active", approvedTopLevel)
	}
	completeSuspensionClearance(t, s, requireSuspensionCaseReference(t, approvedTopLevel))
	if reg := loadTypeRegistrationByRef(t, s, tin, vat.Reference); reg.State != TypeRegistrationStateSuspended {
		t.Fatalf("top-level approved status = %+v", reg)
	}

	proposeIncome := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, income.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "grounds", nil), "")
	assertStatus(t, proposeIncome, http.StatusOK)
	incomeReq := decodeTypeStatusRequest(t, proposeIncome)
	reject := s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/type-status-requests/"+incomeReq.Reference+"/reject",
		actionBody(t, 1, "top-level rejection"), "")
	assertStatus(t, reject, http.StatusOK)
	if reg := decodeTypeRegistration(t, reject); reg.State != TypeRegistrationStateActive ||
		len(reg.StatusRequests) != 1 || reg.StatusRequests[0].DecisionState != TypeStatusRequestRejected {
		t.Fatalf("top-level rejected status = %+v", reg)
	}
	// A request reference belonging to another registration is not found.
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(tin, vat.Reference, incomeReq.Reference, "approve"),
		actionBody(t, 1, "wrong registration"), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/type-status-requests/typeregstat-missing/approve",
		actionBody(t, 1, "missing request"), ""), http.StatusNotFound)

	missingState := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, income.Reference),
		mustJSON(t, map[string]any{"revision": 1, "reason": "missing state"}), "")
	assertStatus(t, missingState, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, missingState).Errors, "/proposed_state"); !ok || issue.Reason != "missing" {
		t.Fatalf("missing proposed state issues = %+v", missingState.Body.String())
	}
	blankState := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, income.Reference),
		proposeStatusBody(t, 1, "  ", "blank state", nil), "")
	assertStatus(t, blankState, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, blankState).Errors, "/proposed_state"); !ok || issue.Reason != "blank" {
		t.Fatalf("blank proposed state issues = %+v", blankState.Body.String())
	}
	longSupporting := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, income.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "long reference",
			map[string]any{"supporting_reference": strings.Repeat("a", 161)}), "")
	assertStatus(t, longSupporting, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, longSupporting).Errors, "/supporting_reference"); !ok || issue.Reason != "too_long" {
		t.Fatalf("long supporting reference issues = %+v", longSupporting.Body.String())
	}
	badDate := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, income.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "bad date",
			map[string]any{"event_date": "not-a-day"}), "")
	assertStatus(t, badDate, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, badDate).Errors, "/event_date"); !ok || issue.Reason != "invalid_format" {
		t.Fatalf("bad event date issues = %+v", badDate.Body.String())
	}
}

func TestR7dSameDayClosureLeavesEmptyIntervalAndAllowsFreshRequest(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000096", "Xena", "Xray", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s, tin, today, "income_tax")
	ref := active["income_tax"].Reference

	closed := proposeAndApproveStatus(t, s, tin, ref, TypeStatusProposalClose,
		"same day cessation", map[string]any{"supporting_reference": "CEASE-SAME-DAY", "event_date": today})
	if closed.State != TypeRegistrationStateClosed || closed.EffectiveStart != today || closed.EffectiveEnd != today {
		t.Fatalf("same day closed registration = %+v", closed)
	}
	if members := decodeTypeRegistrations(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/membership?date="+today, "", "")); len(members) != 0 {
		t.Fatalf("membership on same-day closure = %+v, want empty interval", members)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'type_registration_closed'`, ref); got != 1 {
		t.Fatalf("same-day closure history rows = %d, want 1", got)
	}
	fresh := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "income_tax", "requested_start": today})
	if len(fresh.Registrations) != 1 || fresh.Registrations[0].Reference == ref {
		t.Fatalf("fresh request after same-day closure = %+v", fresh)
	}
}
