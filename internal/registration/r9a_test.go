package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func taxpayerStatusRequestsPath(tin string) string {
	return "/api/v1/taxpayers/" + tin + "/status-requests"
}

func taxpayerStatusPath(tin string) string {
	return "/api/v1/taxpayers/" + tin + "/status"
}

func taxpayerPermissionsPath(tin string) string {
	return "/api/v1/taxpayers/" + tin + "/permissions"
}

func taxpayerStatusDecisionPath(tin, reference, action string) string {
	return "/api/v1/taxpayers/" + tin + "/status-requests/" + reference + "/" + action
}

func decodeTaxpayerStatusRequest(t *testing.T, rec *httptest.ResponseRecorder) TaxpayerStatusRequest {
	t.Helper()
	var req TaxpayerStatusRequest
	if err := json.Unmarshal(rec.Body.Bytes(), &req); err != nil {
		t.Fatalf("decode taxpayer status request body %q: %v", rec.Body.String(), err)
	}
	return req
}

func decodeTaxpayerStatusView(t *testing.T, rec *httptest.ResponseRecorder) TaxpayerStatusView {
	t.Helper()
	var view TaxpayerStatusView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode taxpayer status view body %q: %v", rec.Body.String(), err)
	}
	return view
}

func decodeEffectivePermissions(t *testing.T, rec *httptest.ResponseRecorder) EffectivePermissionsView {
	t.Helper()
	var view EffectivePermissionsView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode effective permissions body %q: %v", rec.Body.String(), err)
	}
	return view
}

func permissionByType(t *testing.T, view EffectivePermissionsView, taxType string) EffectivePermission {
	t.Helper()
	for _, permission := range view.Permissions {
		if permission.Type == taxType {
			return permission
		}
	}
	t.Fatalf("permission for type %q not found in %+v", taxType, view.Permissions)
	return EffectivePermission{}
}

func suspendParent(t *testing.T, s *testServer, tin, reason string) {
	t.Helper()
	propose := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusSuspended, reason, nil), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if statusReq.DecisionState != TypeStatusRequestPending ||
		statusReq.PreviousState != TaxpayerStatusActive ||
		statusReq.ProposedState != TaxpayerStatusSuspended {
		t.Fatalf("parent suspension proposal = %+v", statusReq)
	}
	approve := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "suspension verified"), "")
	assertStatus(t, approve, http.StatusOK)
	view := decodeTaxpayerStatusView(t, approve)
	if view.Status != TaxpayerStatusSuspended {
		t.Fatalf("parent status after approval = %+v", view)
	}
}

func r9aAssertDueActivationBlocked(t *testing.T, s *testServer, tin, payeRef, future string) {
	t.Helper()
	due := s.request(t, tokenService, http.MethodPost, "/api/v1/due-work",
		mustJSON(t, map[string]any{"date": future}), "")
	assertStatus(t, due, http.StatusOK)
	if result := decodeDueWork(t, due); result.ActivatedCount != 0 || result.BlockedCount != 1 {
		t.Fatalf("due work under suspended parent = %+v", result)
	}
	r9aAssertTypeState(t, s, payeRef, TypeRegistrationStateApproved, "approved future PAYE state after blocked activation")
	directActivate := s.request(t, tokenService, http.MethodPost, typeActionPath(tin, payeRef, "activate"),
		approveBody(t, 1), "")
	assertStatus(t, directActivate, http.StatusConflict)
}

func r9aAssertHistoricalMembership(t *testing.T, s *testServer, tin string, days []string) {
	t.Helper()
	for _, historicalDay := range days {
		members := decodeTypeRegistrations(t, s.request(t, tokenOwner, http.MethodGet,
			"/api/v1/taxpayers/"+tin+"/membership?date="+historicalDay, "", ""))
		if len(members) != 2 {
			t.Fatalf("historical membership on %s = %+v, want two active types", historicalDay, members)
		}
		for _, member := range members {
			if member.State != TypeRegistrationStateActive ||
				member.EffectiveState != TypeRegistrationStateActive {
				t.Fatalf("historical membership on %s = %+v, want active effective membership", historicalDay, member)
			}
		}
	}
}

func r9aAssertRestrictedMembership(t *testing.T, s *testServer, tin, suspensionDay string) {
	t.Helper()
	members := decodeTypeRegistrations(t, s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/membership?date="+suspensionDay, "", ""))
	if len(members) != 2 {
		t.Fatalf("membership on suspension day = %+v, want two readable memberships", members)
	}
	for _, member := range members {
		if member.State != TypeRegistrationStateActive || member.ParentState != TaxpayerStatusSuspended ||
			member.EffectiveState != "restricted" || member.EffectiveReason != RestrictionParentSuspended {
			t.Fatalf("restricted membership on suspension day = %+v", member)
		}
	}
}

func r9aAssertSuspensionPermissions(t *testing.T, s *testServer, tin, beforeDay, suspensionDay string) {
	t.Helper()
	historicalPermissions := decodeEffectivePermissions(t, s.request(t, tokenOwner, http.MethodGet,
		taxpayerPermissionsPath(tin)+"?date="+beforeDay, "", ""))
	if historicalPermissions.ParentState != TaxpayerStatusActive || len(historicalPermissions.Permissions) != 2 {
		t.Fatalf("historical effective permissions = %+v", historicalPermissions)
	}
	for _, permission := range historicalPermissions.Permissions {
		if !permission.Allowed || permission.EffectiveState != TypeRegistrationStateActive {
			t.Fatalf("historical permission = %+v, want allowed", permission)
		}
	}
	currentPermissions := decodeEffectivePermissions(t, s.request(t, tokenOwner, http.MethodGet,
		taxpayerPermissionsPath(tin)+"?date="+suspensionDay, "", ""))
	if currentPermissions.ParentState != TaxpayerStatusSuspended ||
		currentPermissions.ParentRestriction != RestrictionParentSuspended {
		t.Fatalf("suspended effective permissions = %+v", currentPermissions)
	}
	r9aAssertAllParentRestricted(t, currentPermissions, "suspended permission")
}

func r9aAssertChildrenUntouchedBySuspension(t *testing.T, s *testServer, vatRef, incomeRef string, historyBefore int64) {
	t.Helper()
	for _, ref := range []string{vatRef, incomeRef} {
		r9aAssertTypeState(t, s, ref, TypeRegistrationStateActive, "child state after parent suspension")
	}
	historyAfter := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target IN ($1, $2)`, vatRef, incomeRef)
	if historyAfter != historyBefore {
		t.Fatalf("parent suspension rewrote child history: %d -> %d", historyBefore, historyAfter)
	}
}

func TestR9aParentSuspensionStopsNewTypeRequestsAndActivationsAndKeepsDatedMembership(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clock := useMutableClock(t, s)
	app := approveBusiness(t, s, "000000101", "Nora", "November", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	day0 := fixedInstant
	day := func(offset int) string { return day0.AddDate(0, 0, offset).Format("2006-01-02") }
	active := activateTypes(t, s, tin, day(0), "vat", "income_tax")
	vatRef := active["vat"].Reference
	incomeRef := active["income_tax"].Reference

	future := day(10)
	futureBatch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "paye", "requested_start": future})
	payeRef := futureBatch.Registrations[0].Reference
	futureApprove := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, payeRef, "approve"),
		approveBody(t, 1), "")
	assertStatus(t, futureApprove, http.StatusOK)
	if reg := decodeTypeRegistration(t, futureApprove); reg.State != TypeRegistrationStateApproved {
		t.Fatalf("future approved PAYE = %+v", reg)
	}

	typeHistoryBefore := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target IN ($1, $2)`, vatRef, incomeRef)

	clock.Set(day0.AddDate(0, 0, 2))
	suspendParent(t, s, tin, "recorded compliance grounds")

	// New type requests stop while the parent is suspended.
	newRequest := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin),
		requestTaxTypesBody(t, []any{map[string]any{"type": "customs_excise", "requested_start": day(2)}}), "")
	assertStatus(t, newRequest, http.StatusConflict)

	// A due activation is blocked and does not become active.
	clock.Set(day0.AddDate(0, 0, 10))
	r9aAssertDueActivationBlocked(t, s, tin, payeRef, future)

	// Prior dated membership remains readable and the suspension did not rewrite
	// the independent status of the child types.
	r9aAssertHistoricalMembership(t, s, tin, []string{day(0), day(1)})
	r9aAssertChildrenUntouchedBySuspension(t, s, vatRef, incomeRef, typeHistoryBefore)

	// Dated membership on and after suspension is still readable, marked with the
	// parent restriction rather than erased.
	r9aAssertRestrictedMembership(t, s, tin, day(2))

	// Effective permissions combine parent and type histories.
	r9aAssertSuspensionPermissions(t, s, tin, day(1), day(2))
}

func TestR9aParentSuspensionBlocksPendingTypeApproval(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000102", "Owen", "Oscar", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	batch := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "vat", "requested_start": today})
	ref := batch.Registrations[0].Reference
	suspendParent(t, s, tin, "recorded compliance grounds")

	approve := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "approve"),
		approveBody(t, 1), "")
	assertStatus(t, approve, http.StatusUnprocessableEntity)
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, ref); got != TypeRegistrationStatePending {
		t.Fatalf("pending type state after refused approval = %q, want pending", got)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE tin = $1`, tin); got != TaxpayerStatusSuspended {
		t.Fatalf("parent status after refused type approval = %q", got)
	}
}

func TestR9aReactivationFailsSameMakerOrAbsentProof(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000103", "Pia", "Papa", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	activateTypes(t, s, tin, today, "vat")
	suspendParent(t, s, tin, "recorded compliance grounds")

	// The maker who proposed the suspension cannot propose reactivation, even
	// with proof attached.
	sameMaker := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusActive, "suspension resolved",
			map[string]any{"supporting_reference": "CURE-1", "event_date": today}), "")
	assertStatus(t, sameMaker, http.StatusForbidden)

	// A different maker still needs the required proof at proposal time.
	noProof := s.request(t, tokenMakerCheckerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusActive, "suspension resolved", nil), "")
	assertStatus(t, noProof, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, noProof).Errors, "/supporting_reference"); !ok || issue.Reason != "missing" {
		t.Fatalf("missing proof issues = %+v", decodeProblem(t, noProof).Errors)
	}
	if issue, ok := findIssue(decodeProblem(t, noProof).Errors, "/event_date"); !ok || issue.Reason != "missing" {
		t.Fatalf("missing proof event date issues = %+v", decodeProblem(t, noProof).Errors)
	}
	future := fixedInstant.AddDate(0, 0, 1).Format("2006-01-02")
	futureProof := s.request(t, tokenMakerCheckerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusActive, "suspension resolved",
			map[string]any{"supporting_reference": "CURE-1", "event_date": future}), "")
	assertStatus(t, futureProof, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, futureProof).Errors, "/event_date"); !ok || issue.Reason != "future_date" {
		t.Fatalf("future proof date issues = %+v", decodeProblem(t, futureProof).Errors)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM taxpayer_status_request WHERE taxpayer = $1`, app.TaxpayerRef); got != 1 {
		t.Fatalf("status request rows after refused proposals = %d, want 1", got)
	}

	propose := s.request(t, tokenMakerCheckerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusActive, "suspension resolved",
			map[string]any{"supporting_reference": "CURE-1", "event_date": today}), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if statusReq.DecisionState != TypeStatusRequestPending || statusReq.SupportingReference != "CURE-1" ||
		statusReq.EventDate != today {
		t.Fatalf("reactivation proposal = %+v", statusReq)
	}

	// The maker of the reactivation request cannot approve it even when they
	// also carry the checker role.
	selfDecide := s.request(t, tokenMakerCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "self approval"), "")
	assertStatus(t, selfDecide, http.StatusForbidden)

	// A request whose proof disappears before decision fails verification and
	// leaves the parent suspended and the request pending.
	if _, err := s.store.Exec(t.Context(),
		`UPDATE taxpayer_status_request SET supporting_reference = '' WHERE reference = $1`,
		statusReq.Reference); err != nil {
		t.Fatalf("remove supporting reference: %v", err)
	}
	unverified := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "proof missing"), "")
	assertStatus(t, unverified, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, unverified).Errors, "/supporting_reference"); !ok || issue.Reason != "missing" {
		t.Fatalf("missing decision proof issues = %+v", decodeProblem(t, unverified).Errors)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE tin = $1`, tin); got != TaxpayerStatusSuspended {
		t.Fatalf("parent status after failed verification = %q", got)
	}
	if got := scalarString(t, s.store,
		`SELECT decision_state FROM taxpayer_status_request WHERE reference = $1`, statusReq.Reference); got != TypeStatusRequestPending {
		t.Fatalf("request state after failed verification = %q, want pending", got)
	}
}

func r9aAssertTypeState(t *testing.T, s *testServer, ref, want, label string) {
	t.Helper()
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, ref); got != want {
		t.Fatalf("%s = %q, want %s", label, got, want)
	}
}

func r9aAssertCount(t *testing.T, s *testServer, query string, arg any, want int64, label string) {
	t.Helper()
	if got := scalarInt(t, s.store, query, arg); got != want {
		t.Fatalf("%s = %d, want %d", label, got, want)
	}
}

func r9aAssertAllParentRestricted(t *testing.T, view EffectivePermissionsView, label string) {
	t.Helper()
	for _, permission := range view.Permissions {
		if permission.Allowed || permission.Reason != RestrictionParentSuspended {
			t.Fatalf("%s = %+v", label, permission)
		}
	}
}

func r9aReactivateParent(t *testing.T, s *testServer, tin, eventDay string) {
	t.Helper()
	reactivateProposal := s.request(t, tokenMakerCheckerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusActive, "suspension resolved",
			map[string]any{"supporting_reference": "RESOLUTION-1", "event_date": eventDay}), "")
	assertStatus(t, reactivateProposal, http.StatusOK)
	reactivateReq := decodeTaxpayerStatusRequest(t, reactivateProposal)
	approved := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, reactivateReq.Reference, "approve"),
		actionBody(t, 1, "independent verification complete"), "")
	assertStatus(t, approved, http.StatusOK)
	view := decodeTaxpayerStatusView(t, approved)
	if view.Status != TaxpayerStatusActive || view.Request == nil ||
		view.Request.DecisionState != TypeStatusRequestApproved ||
		view.Request.DecidedBy != "principal-checker-a" || view.Request.EffectiveDate != eventDay {
		t.Fatalf("reactivated parent view = %+v", view)
	}
}

func r9aAssertRestoredPermissions(t *testing.T, permissions EffectivePermissionsView) {
	t.Helper()
	if permissions.ParentState != TaxpayerStatusActive {
		t.Fatalf("parent state after reactivation = %+v", permissions)
	}
	income := permissionByType(t, permissions, "income_tax")
	if !income.Allowed || income.EffectiveState != TypeRegistrationStateActive || income.Reason != "" {
		t.Fatalf("eligible restored permission = %+v", income)
	}
	vat := permissionByType(t, permissions, "vat")
	if vat.Allowed || vat.Reason != RestrictionTypeSuspended || vat.TypeState != TypeRegistrationStateSuspended {
		t.Fatalf("independently restricted permission = %+v", vat)
	}
	paye := permissionByType(t, permissions, "paye")
	if paye.Allowed || paye.Reason != RestrictionIneligible || len(paye.EligibilityReasons) == 0 {
		t.Fatalf("ineligible permission = %+v", paye)
	}
}

func TestR9aVerifiedIndependentReactivationRestoresOnlyEligibleTypes(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clock := useMutableClock(t, s)
	app := approveBusiness(t, s, "000000104", "Quinn", "Quebec", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	day0 := fixedInstant
	day := func(offset int) string { return day0.AddDate(0, 0, offset).Format("2006-01-02") }
	active := activateTypes(t, s, tin, day(0), "vat", "income_tax", "paye")
	vatRef := active["vat"].Reference
	incomeRef := active["income_tax"].Reference
	payeRef := active["paye"].Reference

	// Independently restrict one child type before the parent suspension.
	vatSuspended := proposeAndApproveStatus(t, s, tin, vatRef,
		TypeStatusProposalSuspended, "type compliance grounds", nil)
	if vatSuspended.State != TypeRegistrationStateSuspended {
		t.Fatalf("independently suspended VAT = %+v", vatSuspended)
	}
	// Make another child ineligible without changing its independent state.
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_profile_version
		 SET profile = jsonb_set(profile, '{employee_count}', '0'::jsonb)
		 WHERE party = $1 AND revision = 1`, app.Party); err != nil {
		t.Fatalf("remove employees from profile: %v", err)
	}

	clock.Set(day0.AddDate(0, 0, 2))
	suspendParent(t, s, tin, "parent compliance grounds")

	// While suspended, every type is restricted by the parent history even if
	// its own history says active.
	suspendedPermissions := decodeEffectivePermissions(t, s.request(t, tokenOwner, http.MethodGet,
		taxpayerPermissionsPath(tin)+"?date="+day(2), "", ""))
	if suspendedPermissions.ParentState != TaxpayerStatusSuspended || len(suspendedPermissions.Permissions) != 3 {
		t.Fatalf("permissions during parent suspension = %+v", suspendedPermissions)
	}
	r9aAssertAllParentRestricted(t, suspendedPermissions, "permission during parent suspension")

	clock.Set(day0.AddDate(0, 0, 4))
	r9aReactivateParent(t, s, tin, day(4))

	// Only the eligible, active type is effectively restored. The independently
	// suspended type and the ineligible type stay restricted.
	r9aAssertRestoredPermissions(t, decodeEffectivePermissions(t, s.request(t, tokenOwner, http.MethodGet,
		taxpayerPermissionsPath(tin)+"?date="+day(4), "", "")))

	// Parent reactivation did not rewrite child states or prior child history.
	r9aAssertTypeState(t, s, vatRef, TypeRegistrationStateSuspended, "VAT state after parent reactivation")
	r9aAssertTypeState(t, s, incomeRef, TypeRegistrationStateActive, "income state after parent reactivation")
	r9aAssertTypeState(t, s, payeRef, TypeRegistrationStateActive, "PAYE state after parent reactivation")
	r9aAssertCount(t, s,
		`SELECT count(*) FROM taxpayer_status_decision WHERE target = $1 AND action = 'reactivated'`,
		app.TaxpayerRef, 1, "reactivation decision rows")
	r9aAssertCount(t, s,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'taxpayer_reactivated'`,
		app.TaxpayerRef, 1, "reactivation history rows")

	// Historical parent history still reports the suspended interval.
	historical := decodeEffectivePermissions(t, s.request(t, tokenOwner, http.MethodGet,
		taxpayerPermissionsPath(tin)+"?date="+day(3), "", ""))
	if historical.ParentState != TaxpayerStatusSuspended || historical.ParentRestriction != RestrictionParentSuspended {
		t.Fatalf("historical parent permissions = %+v", historical)
	}

	// Restoring the ineligible type's profile facts makes it effective again
	// while the independently suspended type remains restricted.
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_profile_version
		 SET profile = jsonb_set(profile, '{employee_count}', '3'::jsonb)
		 WHERE party = $1 AND revision = 1`, app.Party); err != nil {
		t.Fatalf("restore employees to profile: %v", err)
	}
	afterRestore := decodeEffectivePermissions(t, s.request(t, tokenOwner, http.MethodGet,
		taxpayerPermissionsPath(tin)+"?date="+day(4), "", ""))
	if payeAfter := permissionByType(t, afterRestore, "paye"); !payeAfter.Allowed {
		t.Fatalf("restored PAYE permission = %+v", payeAfter)
	}
	if vatAfter := permissionByType(t, afterRestore, "vat"); vatAfter.Allowed || vatAfter.Reason != RestrictionTypeSuspended {
		t.Fatalf("VAT permission after restore = %+v", vatAfter)
	}
}

func TestR9aParentStatusAuthorizationValidationRejectionAndPersistence(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000105", "Rita", "Romeo", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	activateTypes(t, s, tin, today, "vat")

	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusSuspended, "owner cannot propose", nil), ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusSuspended, "checker cannot propose", nil), ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusSuspended, "wrong office", nil), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		mustJSON(t, map[string]any{"revision": 1, "reason": "missing state"}), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, "  ", "blank state", nil), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, "liquidated", "unknown state", nil), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusSuspended, "", nil), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 99, TaxpayerStatusSuspended, "stale revision", nil), ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusSuspended, "bad date",
			map[string]any{"event_date": "not-a-day"}), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusSuspended, "long proof",
			map[string]any{"supporting_reference": strings.Repeat("a", 161)}), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost,
		"/api/v1/taxpayers/not-a-tin/status-requests",
		proposeStatusBody(t, 1, TaxpayerStatusSuspended, "bad tin", nil), ""), http.StatusUnprocessableEntity)

	propose := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusSuspended, "grounds recorded", nil), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if statusReq.Taxpayer != app.TaxpayerRef || statusReq.Maker != "principal-maker-a" ||
		statusReq.Reason != "grounds recorded" {
		t.Fatalf("parent status proposal = %+v", statusReq)
	}
	// Only one pending request may exist per target.
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusSuspended, "second pending", nil), ""), http.StatusConflict)

	// Maker, wrong office and missing request paths are refused cleanly.
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "maker cannot decide"), ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerB, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "wrong office"), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/taxpayer-status-requests/taxpayerstat-missing/approve",
		actionBody(t, 1, "missing"), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "reject"),
		actionBody(t, 1, ""), ""), http.StatusUnprocessableEntity)

	reject := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "reject"),
		actionBody(t, 1, "insufficient grounds"), "")
	assertStatus(t, reject, http.StatusOK)
	rejectedView := decodeTaxpayerStatusView(t, reject)
	if rejectedView.Status != TaxpayerStatusActive || rejectedView.Request == nil ||
		rejectedView.Request.DecisionState != TypeStatusRequestRejected ||
		rejectedView.Request.DecisionReason != "insufficient grounds" {
		t.Fatalf("rejected parent status view = %+v", rejectedView)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE tin = $1`, tin); got != TaxpayerStatusActive {
		t.Fatalf("parent status after rejection = %q", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'taxpayer_status_rejected'`, app.TaxpayerRef); got != 1 {
		t.Fatalf("rejected parent status history rows = %d, want 1", got)
	}

	// A stale pending request can be replaced, and top-level decision routes work.
	replacement := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusSuspended, "fresh grounds", nil), "")
	assertStatus(t, replacement, http.StatusOK)
	replacementReq := decodeTaxpayerStatusRequest(t, replacement)
	topApprove := s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/taxpayer-status-requests/"+replacementReq.Reference+"/approve",
		actionBody(t, 1, "verified at top level"), "")
	assertStatus(t, topApprove, http.StatusOK)
	if view := decodeTaxpayerStatusView(t, topApprove); view.Status != TaxpayerStatusSuspended {
		t.Fatalf("top-level approved parent status = %+v", view)
	}

	// Status, history and effective-permission reads are scoped to the owner and
	// serving office staff.
	statusRead := s.request(t, tokenAuditorA, http.MethodGet, taxpayerStatusPath(tin), "", "")
	assertStatus(t, statusRead, http.StatusOK)
	statusView := decodeTaxpayerStatusView(t, statusRead)
	if statusView.Status != TaxpayerStatusSuspended || len(statusView.StatusRequests) != 2 ||
		len(statusView.History) < 3 || len(statusView.EffectivePermissions) != 1 {
		t.Fatalf("parent status view = %+v", statusView)
	}
	if statusView.EffectivePermissions[0].Allowed || statusView.EffectivePermissions[0].Reason != RestrictionParentSuspended {
		t.Fatalf("parent status effective permissions = %+v", statusView.EffectivePermissions)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, taxpayerStatusRequestsPath(tin), "", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodGet, taxpayerPermissionsPath(tin), "", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenAuditorA, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/effective-permissions", "", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenOther, http.MethodGet, taxpayerStatusPath(tin), "", ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodGet, taxpayerPermissionsPath(tin), "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet,
		taxpayerPermissionsPath(tin)+"?date=bad-day", "", ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet,
		taxpayerPermissionsPath("000000000"), "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet,
		taxpayerStatusPath("bad-tin"), "", ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, taxpayerStatusPath(tin), "{}", ""), http.StatusMethodNotAllowed)

	// The parent status decision log is append-only at the persistence boundary.
	if _, err := s.store.Exec(t.Context(),
		`UPDATE taxpayer_status_decision SET reason = 'rewritten' WHERE target = $1`, app.TaxpayerRef); err == nil {
		t.Fatal("taxpayer_status_decision update unexpectedly succeeded")
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM taxpayer_status_decision WHERE target = $1 AND action = 'suspended'`, app.TaxpayerRef); got != 1 {
		t.Fatalf("suspended parent decision rows = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE tin = $1`, tin); got != TaxpayerStatusSuspended {
		t.Fatalf("persisted parent status = %q, want suspended", got)
	}

	// Empty principals are refused at the service boundary, and unsupported
	// transitions are refused by the pure transition table.
	if _, err := s.svc.ProposeTaxpayerStatus(t.Context(), auth.Principal{}, "req-empty-parent", tin,
		TaxpayerStatusProposalRequest{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor parent proposal error = %v, want forbidden", err)
	}
	if _, err := s.svc.ApproveTaxpayerStatus(t.Context(), auth.Principal{}, "req-empty-parent-decide",
		tin, statusReq.Reference, TaxpayerStatusDecisionRequest{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor parent decision error = %v, want forbidden", err)
	}
}

func TestR9aEmptyActorAndCancelPendingParentRequestPaths(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000106", "Sam", "Sierra", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")

	propose := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusSuspended, "pending", nil), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)

	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "reject"),
		actionBody(t, 1, "not enough evidence"), ""), http.StatusOK)

	replacement := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusSuspended, "new grounds", nil), "")
	assertStatus(t, replacement, http.StatusOK)
	req := decodeTaxpayerStatusRequest(t, replacement)
	// Replaying a decision after the first decision is a conflict.
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, req.Reference, "approve"),
		actionBody(t, 1, "verified"), ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, req.Reference, "reject"),
		actionBody(t, 1, "late rejection"), ""), http.StatusConflict)

	// The parent status view defaults to today and reports the effective date.
	view := decodeTaxpayerStatusView(t, s.request(t, tokenOwner, http.MethodGet, taxpayerStatusPath(tin), "", ""))
	if view.Date != today || view.EffectiveDate != today || view.Status != TaxpayerStatusSuspended {
		t.Fatalf("default parent status view = %+v", view)
	}
	// A service-level historical status read reflects the parent history.
	status, err := s.svc.TaxpayerStatusAsOf(t.Context(), auth.Principal{
		ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant},
	}, "req-history-status", tin, today)
	if err != nil || status.Status != TaxpayerStatusSuspended {
		t.Fatalf("service historical status = %+v/%v", status, err)
	}
}

func TestR9aEffectivePermissionAndParentHistoryDomainRules(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		parentState string
		typeState   string
		wantAllow   bool
		wantReason  string
	}{
		{"active parent active type allowed", TaxpayerStatusActive, TypeRegistrationStateActive, true, ""},
		{"suspended parent active type denied", TaxpayerStatusSuspended, TypeRegistrationStateActive, false, RestrictionParentSuspended},
		{"dormant parent active type denied", TaxpayerStatusDormant, TypeRegistrationStateActive, false, RestrictionParentDormant},
		{"unknown parent denied", "deregistered", TypeRegistrationStateActive, false, RestrictionParentInactive},
		{"active parent suspended type denied", TaxpayerStatusActive, TypeRegistrationStateSuspended, false, RestrictionTypeSuspended},
		{"suspended parent suspended type denied", TaxpayerStatusSuspended, TypeRegistrationStateSuspended, false, RestrictionParentSuspended},
		{"active parent closed type denied", TaxpayerStatusActive, TypeRegistrationStateClosed, false, RestrictionTypeClosed},
		{"active parent pending type denied", TaxpayerStatusActive, TypeRegistrationStatePending, false, RestrictionTypeInactive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			allowed, reason := DeriveEffectivePermission(tc.parentState, tc.typeState)
			if allowed != tc.wantAllow || reason != tc.wantReason {
				t.Fatalf("DeriveEffectivePermission(%q, %q) = %v/%q, want %v/%q",
					tc.parentState, tc.typeState, allowed, reason, tc.wantAllow, tc.wantReason)
			}
		})
	}

	r9aCheckStatusTransitions(t)
	r9aCheckParentStateHistory(t)
	r9aCheckParseProposedState(t)
	r9aCheckParseProposal(t)
}

func r9aCheckStatusTransitions(t *testing.T) {
	t.Helper()
	if event, ok := TaxpayerStatusTransition(TaxpayerStatusActive, TaxpayerStatusSuspended); !ok ||
		event.Action != ActionTaxpayerSuspended || event.NextState != TaxpayerStatusSuspended {
		t.Fatalf("active to suspended transition = %+v/%v", event, ok)
	}
	if event, ok := TaxpayerStatusTransition(TaxpayerStatusSuspended, TaxpayerStatusActive); !ok ||
		event.Action != ActionTaxpayerReactivated || event.NextState != TaxpayerStatusActive {
		t.Fatalf("suspended to active transition = %+v/%v", event, ok)
	}
	if _, ok := TaxpayerStatusTransition(TaxpayerStatusActive, "liquidated"); ok {
		t.Fatal("unknown terminal parent transition unexpectedly allowed")
	}
	if event, ok := TaxpayerStatusTransition(TaxpayerStatusActive, TaxpayerStatusDeregistered); !ok ||
		event.Action != ActionTaxpayerDeregistered {
		t.Fatalf("active to deregistered transition = %+v/%v", event, ok)
	}
	if _, ok := TaxpayerStatusTransition(TaxpayerStatusDeregistered, TaxpayerStatusActive); ok {
		t.Fatal("terminal deregistered reactivation unexpectedly allowed")
	}
	if _, ok := TaxpayerStatusTransition("unknown", TaxpayerStatusSuspended); ok {
		t.Fatal("unknown source transition unexpectedly allowed")
	}
}

func r9aCheckParentStateHistory(t *testing.T) {
	t.Helper()
	base := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	entries := []audit.HistoryEntry{
		{Action: "tin_assigned", NextState: TaxpayerStatusActive, RecordedAt: base},
		{Action: ActionTaxpayerStatusProposed, NextState: TaxpayerStatusActive, RecordedAt: base.AddDate(0, 0, 1)},
		{Action: ActionTaxpayerSuspended, NextState: TaxpayerStatusSuspended, RecordedAt: base.AddDate(0, 0, 2)},
		{Action: ActionTaxpayerReactivated, NextState: TaxpayerStatusActive, RecordedAt: base.AddDate(0, 0, 4)},
	}
	for _, tc := range []struct {
		day  int
		want string
	}{
		{0, TaxpayerStatusActive},
		{1, TaxpayerStatusActive},
		{2, TaxpayerStatusSuspended},
		{3, TaxpayerStatusSuspended},
		{4, TaxpayerStatusActive},
	} {
		day := base.AddDate(0, 0, tc.day).Format("2006-01-02")
		if got := parentStateAsOf(entries, day, "fallback"); got != tc.want {
			t.Fatalf("parentStateAsOf(day %d) = %q, want %q", tc.day, got, tc.want)
		}
	}
	if got := parentStateAsOf(nil, "2026-12-15", TaxpayerStatusSuspended); got != TaxpayerStatusSuspended {
		t.Fatalf("parentStateAsOf fallback = %q, want suspended", got)
	}
	if got := parentSuspensionMakerFromHistory([]audit.HistoryEntry{
		{Action: ActionTaxpayerSuspended, Actor: "approver"},
	}, 0); got != "approver" {
		t.Fatalf("suspension maker fallback = %q, want approver", got)
	}
	if got := parentSuspensionMakerFromHistory([]audit.HistoryEntry{
		{Action: ActionTaxpayerSuspended, Actor: "older-approver"},
		{Action: ActionTaxpayerSuspended, Actor: "approver"},
	}, 1); got != "older-approver" {
		t.Fatalf("suspension maker prior cycle = %q, want older-approver", got)
	}
}

func r9aCheckParseProposedState(t *testing.T) {
	t.Helper()
	blank := "   "
	bad := "archived"
	good := TaxpayerStatusSuspended
	for _, tc := range []struct {
		label      string
		input      *string
		wantState  string
		wantReason string
	}{
		{"missing", nil, "", reasonMissing},
		{"blank", &blank, "", "blank"},
		{"invalid", &bad, "archived", "invalid"},
		{"valid", &good, TaxpayerStatusSuspended, ""},
	} {
		issues := issueList{}
		got := parseTaxpayerStatusProposedState(tc.input, &issues)
		if got != tc.wantState {
			t.Fatalf("%s parent state parse = %q/%+v", tc.label, got, issues)
		}
		if tc.wantReason == "" {
			if len(issues) != 0 {
				t.Fatalf("%s parent state parse = %q/%+v", tc.label, got, issues)
			}
			continue
		}
		if len(issues) != 1 || issues[0].Reason != tc.wantReason {
			t.Fatalf("%s parent state parse = %q/%+v", tc.label, got, issues)
		}
	}
}

func r9aCheckParseProposal(t *testing.T) {
	t.Helper()
	proposal := TaxpayerStatusProposalRequest{
		Revision: stringInt(1), ProposedState: stringPtr(TaxpayerStatusActive),
		Reason: stringPtr("resume"), SupportingReference: stringPtr("PROOF"), EventDate: stringPtr("2026-12-15"),
	}
	if _, _, _, _, err := parseTaxpayerStatusProposal(proposal, TaxpayerStatusSuspended, 1, "2026-12-15"); err != nil {
		t.Fatalf("valid parent proposal parse error = %v", err)
	}
	if _, _, _, _, err := parseTaxpayerStatusProposal(proposal, TaxpayerStatusActive, 1, "2026-12-15"); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("invalid parent transition parse error = %v, want conflict", err)
	}
	proposal.Revision = stringInt(2)
	if _, _, _, _, err := parseTaxpayerStatusProposal(proposal, TaxpayerStatusSuspended, 1, "2026-12-15"); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale parent proposal parse error = %v, want stale revision", err)
	}
}

func TestR9aParentServiceVerificationAndHistoryFallback(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	app := approveBusiness(t, s, "000000107", "Tess", "Tango", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	activateTypes(t, s, tin, today, "vat")
	makerA := auth.Principal{
		ID: "principal-maker-a", Roles: []auth.Role{auth.RoleMaker},
		Office: "A", Offices: []auth.Office{"A"},
	}
	checkerA := auth.Principal{
		ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"},
	}
	owner := auth.Principal{
		ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant},
	}

	statusReq, err := s.svc.ProposeTaxpayerStatus(ctx, makerA, "req-parent-alias-propose", tin,
		TaxpayerStatusProposalRequest{
			Revision: stringInt(1), ProposedState: stringPtr(TaxpayerStatusSuspended),
			Reason: stringPtr("grounds recorded"),
		})
	if err != nil || statusReq.DecisionState != TypeStatusRequestPending {
		t.Fatalf("ProposeTaxpayerStatus = %+v/%v", statusReq, err)
	}
	rejected, err := s.svc.RejectTaxpayerStatus(ctx, checkerA, "req-parent-alias-reject", tin,
		statusReq.Reference, TaxpayerStatusDecisionRequest{
			Revision: stringInt(1), Reason: stringPtr("insufficient grounds"),
		})
	if err != nil || rejected.Status != TaxpayerStatusActive {
		t.Fatalf("RejectTaxpayerStatus = %+v/%v", rejected, err)
	}

	second, err := s.svc.ProposeTaxpayerStatus(ctx, makerA, "req-parent-alias-propose-2", tin,
		TaxpayerStatusProposalRequest{
			Revision: stringInt(1), ProposedState: stringPtr(TaxpayerStatusSuspended),
			Reason: stringPtr("fresh grounds"),
		})
	if err != nil {
		t.Fatalf("second parent proposal: %v", err)
	}
	approved, err := s.svc.ApproveTaxpayerStatus(ctx, checkerA, "req-parent-alias-approve", tin,
		second.Reference, TaxpayerStatusDecisionRequest{
			Revision: stringInt(1), Reason: stringPtr("verified"),
		})
	if err != nil || approved.Status != TaxpayerStatusSuspended {
		t.Fatalf("ApproveTaxpayerStatus = %+v/%v", approved, err)
	}
	permissions, err := s.svc.EffectivePermissions(ctx, owner, "req-parent-alias-perms", tin)
	if err != nil || permissions.ParentState != TaxpayerStatusSuspended || len(permissions.Permissions) != 1 ||
		permissions.Permissions[0].Allowed {
		t.Fatalf("EffectivePermissions = %+v/%v", permissions, err)
	}
	r9aCheckParentReadEdges(t, s, owner, tin, today)

	r9aCheckParentDirectEdges(t, s.svc, today)

	// Remove the persisted suspension request so reactivation independence must
	// fall back to the parent history actor.
	if _, err := s.store.Exec(ctx, `DELETE FROM taxpayer_status_request WHERE taxpayer = $1`, app.TaxpayerRef); err != nil {
		t.Fatalf("delete parent status requests: %v", err)
	}
	fallbackSameMaker := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusActive, "resolved",
			map[string]any{"supporting_reference": "CURE-HISTORY", "event_date": today}), "")
	assertStatus(t, fallbackSameMaker, http.StatusForbidden)
	fallbackOtherMaker := s.request(t, tokenMakerCheckerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusActive, "resolved",
			map[string]any{"supporting_reference": "CURE-HISTORY", "event_date": today}), "")
	assertStatus(t, fallbackOtherMaker, http.StatusOK)

	r9aCheckTaxpayerStatusContextEdges(t, s, tin)
}

// r9aCheckParentReadEdges covers empty-actor refusals, an unknown TIN and the
// owner's list of both status requests.
func r9aCheckParentReadEdges(t *testing.T, s *testServer, owner auth.Principal, tin, today string) {
	t.Helper()
	ctx := t.Context()
	if _, err := s.svc.EffectivePermissionsAsOf(ctx, auth.Principal{}, "req-parent-empty-perms", tin, today); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor effective permissions error = %v, want forbidden", err)
	}
	if _, err := s.svc.TaxpayerStatusAsOf(ctx, auth.Principal{}, "req-parent-empty-status", tin, today); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor taxpayer status error = %v, want forbidden", err)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, taxpayerStatusPath("000000000"), "", ""),
		http.StatusNotFound)
	requests, err := s.svc.ListTaxpayerStatusRequests(ctx, owner, "req-parent-alias-list", tin)
	if err != nil || len(requests) != 2 {
		t.Fatalf("ListTaxpayerStatusRequests = %+v/%v", requests, err)
	}
	if _, err := s.svc.ListTaxpayerStatusRequests(ctx, owner, "req-parent-alias-bad-tin", "bad-tin"); err == nil {
		t.Fatal("bad TIN status list unexpectedly succeeded")
	}
}

// r9aCheckParentDirectEdges covers the reactivation proof and decision
// parsing branches the parent routes reach.
func r9aCheckParentDirectEdges(t *testing.T, svc *Service, today string) {
	t.Helper()
	// Direct verification edge branches.
	if err := svc.verifyParentReactivation(TaxpayerStatusRequest{}, today); err == nil {
		t.Fatal("missing reactivation proof unexpectedly passed")
	}
	if err := svc.verifyParentReactivation(TaxpayerStatusRequest{
		SupportingReference: "PROOF", EventDate: "not-a-day",
	}, today); err == nil {
		t.Fatal("invalid reactivation proof date unexpectedly passed")
	}
	future := fixedInstant.AddDate(0, 0, 1).Format("2006-01-02")
	if err := svc.verifyParentReactivation(TaxpayerStatusRequest{
		SupportingReference: "PROOF", EventDate: future,
	}, today); err == nil {
		t.Fatal("future reactivation proof date unexpectedly passed")
	}
	if err := svc.verifyParentReactivation(TaxpayerStatusRequest{
		SupportingReference: "PROOF", EventDate: today,
	}, today); err != nil {
		t.Fatalf("valid reactivation proof error = %v", err)
	}

	// Decision parsing edges: missing reason and stale revision.
	if _, err := parseParentStatusDecision(TaxpayerStatusDecisionRequest{Revision: stringInt(1)},
		1, parentActionContext{partyInfo: partyRecord{Reference: "party", Office: "A"}}); err == nil {
		t.Fatal("missing decision reason unexpectedly passed")
	}
	if _, err := parseParentStatusDecision(TaxpayerStatusDecisionRequest{
		Revision: stringInt(99), Reason: stringPtr("reason"),
	}, 1, parentActionContext{partyInfo: partyRecord{Reference: "party", Office: "A"}}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale decision revision error = %v, want stale revision", err)
	}
}

// r9aCheckTaxpayerStatusContextEdges covers a missing taxpayer and a status
// request that belongs to another TIN.
func r9aCheckTaxpayerStatusContextEdges(t *testing.T, s *testServer, tin string) {
	t.Helper()
	ctx := t.Context()
	// Direct resolution edges: missing taxpayer and a request for another TIN.
	if err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := s.svc.resolveTaxpayerStatusContext(ctx, tx, "", TaxpayerStatusRequest{Taxpayer: "taxpayer-missing"}); err == nil {
			t.Fatal("missing taxpayer status context unexpectedly resolved")
		}
		if _, err := s.svc.resolveTaxpayerStatusContext(ctx, tx, tin, TaxpayerStatusRequest{
			Taxpayer: "taxpayer-other",
		}); err == nil {
			t.Fatal("mismatched taxpayer status context unexpectedly resolved")
		}
		return nil
	}); err != nil {
		t.Fatalf("resolve context edges: %v", err)
	}
}

func TestR9aParentStatusRechecksGuardsOnDecision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	app := approveBusiness(t, s, "000000108", "Uma", "Victor", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	activateTypes(t, s, tin, today, "vat")

	propose := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, TaxpayerStatusSuspended, "grounds recorded", nil), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)

	// A stale decision revision is refused without changing the request.
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 99, "stale decision"), ""), http.StatusConflict)

	// An invalid stored transition is rechecked at decision time.
	if _, err := s.store.Exec(ctx,
		`UPDATE taxpayer_status_request
		 SET proposed_state = 'active', supporting_reference = 'PROOF', event_date = $2::date
		 WHERE reference = $1`, statusReq.Reference, today); err != nil {
		t.Fatalf("corrupt pending parent request: %v", err)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "invalid transition"), ""), http.StatusConflict)
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE tin = $1`, tin); got != TaxpayerStatusActive {
		t.Fatalf("parent status after invalid transition decision = %q", got)
	}

	// A request whose target status changed before decision is stale and fails.
	if _, err := s.store.Exec(ctx,
		`UPDATE taxpayer_status_request
		 SET proposed_state = 'suspended', supporting_reference = '', event_date = NULL
		 WHERE reference = $1`, statusReq.Reference); err != nil {
		t.Fatalf("restore pending parent request: %v", err)
	}
	if _, err := s.store.Exec(ctx,
		`UPDATE taxpayer SET status = 'suspended' WHERE tin = $1`, tin); err != nil {
		t.Fatalf("simulate external parent status change: %v", err)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "stale state"), ""), http.StatusConflict)
}

func TestR9aParentStatusPersistenceEdgeFailures(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()

	if _, _, found, err := loadTaxpayerStatusState(ctx, s.store, "taxpayer-missing", false); err != nil || found {
		t.Fatalf("missing taxpayer status state = found %v, err %v", found, err)
	}
	if err := insertTaxpayerStatusRequest(ctx, s.store, TaxpayerStatusRequest{
		Reference: "taxpayerstat-invalid-date", EventDate: "not-a-day",
	}); err == nil {
		t.Fatal("invalid stored event date unexpectedly inserted")
	}
	if _, err := updateTaxpayerStatusRequestDecision(ctx, s.store, taxpayerStatusDecisionUpdate{
		reference: "taxpayerstat-missing", decisionState: TypeStatusRequestRejected,
		decidedBy: "actor", reason: "reason", effectiveDate: "not-a-day", now: fixedInstant,
	}); err == nil {
		t.Fatal("invalid effective date unexpectedly updated a status request")
	}
	if updated, err := updateTaxpayerStatusRow(ctx, s.store, "taxpayer-missing",
		TaxpayerStatusActive, TaxpayerStatusSuspended); err != nil || updated {
		t.Fatalf("missing taxpayer status update = %v/%v", updated, err)
	}
	if err := insertTaxpayerStatusDecision(ctx, s.store, Decision{
		Target: "taxpayer-missing", Revision: 1, Action: "not-an-action", Actor: "actor",
		Office: "A", Reason: "reason", RecordedAt: fixedInstant, PackVersion: "edition",
	}); err == nil {
		t.Fatal("invalid parent status decision action unexpectedly inserted")
	}

	checkerA := auth.Principal{
		ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"},
	}
	if _, err := s.svc.ApproveTaxpayerStatus(ctx, checkerA, "req-empty-status-ref", "000000000", "",
		TaxpayerStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("missing")}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("empty status reference decision error = %v, want not found", err)
	}
}

func stringInt(value int) *int { return &value }
