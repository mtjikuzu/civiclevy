package registration

import (
	"errors"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestE14nContributorCannotApproveHighImpactDecisions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		check func(*testing.T)
	}{
		{"force", func(t *testing.T) {
			t.Helper()
			s := newTestServer(t)
			app := e6aSubmittedCompulsoryApp(t, s, tokenMakerCheckerA, "000000002")
			assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, approvePath(app.Reference), approveBody(t, 1), ""), http.StatusForbidden)
			e6aAssertNoCompulsoryEffects(t, s, app)
		}},
		{"duplicate merge", func(t *testing.T) {
			t.Helper()
			s := newTestServer(t)
			ref, candidate := confirmDuplicate(t, s)
			body := mustJSON(t, map[string]any{"revision": 1, "reason": "confirmed match", "link_candidate": candidate})
			assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, rejectPath(ref), body, ""), http.StatusForbidden)
			requireEqual(t, "links", scalarInt(t, s.store, "SELECT count(*) FROM duplicate_application_link WHERE application=$1", ref), 0)
		}},
		{"suspension", func(t *testing.T) {
			t.Helper()
			f := newE3bFixture(t, "000000904", "Quin", "Quest")
			c := e3bOpenCase(t, f, "pending review")
			ready := e3bEvaluate(t, f, c.Reference)
			e3bAssertClearedCase(t, ready)
			actor := e3bSupervisor
			actor.Roles = []auth.Role{auth.RoleSupervisor, auth.RoleChecker}
			_, err := f.s.svc.ApproveSuspensionCase(t.Context(), actor, "self", c.Reference, SuspensionCaseDecisionRequest{Reason: stringPtr("self approval")})
			requireTrue(t, "initiator barred", errors.Is(err, domain.ErrForbidden))
			requireEqual(t, "unchanged case", e3fCaseRevision(t, f.s, c.Reference), int64(ready.Revision))
			requireEqual(t, "VAT", e3bRegistrationState(t, f, f.vat.Reference), TypeRegistrationStateActive)
		}},
		{"closure", func(t *testing.T) {
			t.Helper()
			f := newE4cFixture(t, "000000971", "Aria", "Amber")
			tin := f.app.Taxpayer.TIN
			body := proposeStatusBody(t, 1, TaxpayerStatusDeregistered, "terminal grounds", map[string]any{
				"supporting_reference": "CESS-E14N", "event_date": "2026-06-18", "verification": documentaryClosureVerification("CESS-E14N", "2026-06-18")})
			rec := f.s.request(t, tokenMakerCheckerA, http.MethodPost, taxpayerStatusRequestsPath(tin), body, "")
			assertStatus(t, rec, http.StatusOK)
			ref := decodeTaxpayerStatusRequest(t, rec).Reference
			assertStatus(t, f.s.request(t, tokenMakerCheckerA, http.MethodPost, taxpayerStatusDecisionPath(tin, ref, "approve"), actionBody(t, 1, "self approval"), ""), http.StatusForbidden)
			requireEqual(t, "closure", scalarString(t, f.s.store, "SELECT decision_state FROM taxpayer_status_request WHERE reference=$1", ref), TypeStatusRequestPending)
		}},
		{"transfer", func(t *testing.T) {
			t.Helper()
			s := newTestServer(t)
			app := approveIndividual(t, s)
			// The checker-and-supervisor opens an authority promotion, then may not approve it.
			rec := s.request(t, dualReviewer, http.MethodPost, e5AuthorityPath(app.Taxpayer.TIN), mustJSON(t, AuthorityTransferRequest{
				ToOffice: "B", ToSegment: "large", Promote: true, Address: districtAddress(s, 5), Reason: "authority decision"}), "")
			assertStatus(t, rec, http.StatusOK)
			c := decodeTransferCase(t, rec)
			assertStatus(t, s.request(t, dualReviewer, http.MethodPost, e5ApprovePath(c.Reference), e5ApproveBody(t, 1), ""), http.StatusForbidden)
			requireEqual(t, "transfer", scalarString(t, s.store, "SELECT state FROM transfer_case WHERE reference=$1", c.Reference), TransferStatePending)
			e5HandOver(t, s, tokenSupervisor, c.Reference, 1)
		}},
		{"succession", func(t *testing.T) {
			t.Helper()
			f := newSuccessionFixture(t, "merger")
			f.record(t)
			f.approve(t, tokenMakerCheckerA, http.StatusForbidden)
			requireEqual(t, "succession", scalarInt(t, f.store, "SELECT revision FROM business_succession WHERE reference=$1", f.ref), 1)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { t.Parallel(); tc.check(t) })
	}
}

func TestE14nBranchAndDirectorRequireIndependentDocumentedReview(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ field, outcome, state string }{
		{"branch", CheckOutcomePassed, StateCompleted},
		{"branch", CheckOutcomeFailed, StateSubmitted},
		{"branch", CheckOutcomeUnavailable, StateHeld},
		{"director", CheckOutcomeFailed, StateSubmitted},
		{"director", CheckOutcomeUnavailable, StateHeld},
	} {
		t.Run(tc.field+"/"+tc.outcome, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			p, b := branchCompany()
			app := approveBranchCompany(t, s, p)
			if tc.field == "branch" {
				b[1]["activity"] = "Wholesale"
			} else {
				p["ownership"] = append(p["ownership"].([]map[string]any), map[string]any{"role": "director", "full_name": "Synthetic Director", "identifier": "DIR"})
			}
			if tc.outcome == CheckOutcomeUnavailable {
				s.svc.simulations[registryProvider] = simulation{fault: tc.outcome}
			} else {
				e2mRegistryMatch(s, tc.outcome == CheckOutcomePassed)
			}
			ref := e2cAmendment(t, s, p).Reference
			e14nAddContributor(t, s, ref)
			rec := submitDraft(t, s, tokenOwner, ref, 1, "")
			assertStatus(t, rec, http.StatusOK)
			got := decodeApp(t, rec)
			requireEqual(t, "route", got.TierRouting.Tier, 2)
			requireEqual(t, "state", got.State, tc.state)
			if tc.state == StateCompleted {
				e2mAssertAutomatedMatchAudit(t, s, ref)
				return
			}
			e14nCheckReview(t, s, app.Party, ref)
		})
	}
}

func TestE14nMatchCannotClearTaxTypeOrBeneficialOwner(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		tax, proof, docs bool
		status           int
		versions, types  int64
	}{
		{"tax missing proof", true, false, true, http.StatusConflict, 1, 0},
		{"owner missing documents", false, true, false, http.StatusConflict, 1, 0},
		{"tax independent", true, true, true, http.StatusOK, 2, 1},
		{"owner independent", false, true, true, http.StatusOK, 2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			p, b := branchCompany()
			p["employee_count"] = 3
			app := approveBranchCompany(t, s, p)
			e2mRegistryMatch(s, true)
			b[1]["activity"] = "Wholesale"
			var choices []any
			if tc.tax {
				choices = []any{map[string]any{"type": "paye", "requested_start": fixedInstant.Format(isoDateLayout)}}
			} else {
				p["ownership"] = append(p["ownership"].([]map[string]any), map[string]any{"role": "director", "full_name": "Synthetic Owner", "identifier": "BO1", "voting_percent": "30"})
			}
			ref := e2cDraft(t, s, PurposeProfileAmendment, p, choices).Reference
			e14nAddContributor(t, s, ref)
			body := map[string]any{"revision": 1}
			if tc.proof {
				body["step_up_proof"] = "proof"
			}
			if tc.docs {
				body["evidence_references"] = []string{e2mReviewEvidence}
			}
			rec := s.request(t, tokenOwner, http.MethodPost, submitPath(ref), mustJSON(t, body), "")
			assertStatus(t, rec, http.StatusOK)
			requireEqual(t, "tier", decodeApp(t, rec).TierRouting.Tier, 3)
			assertStatus(t, e2mApproveWithEvidence(t, s, tokenMakerCheckerA, ref, []string{e2mReviewEvidence}), http.StatusForbidden)
			e2mAssertPendingOldValue(t, s, app.Party, ref)
			assertStatus(t, e2mApproveWithEvidence(t, s, tokenCheckerA, ref, []string{e2mReviewEvidence}), tc.status)
			requireEqual(t, "carried contributor", scalarInt(t, s.store, `SELECT count(*) FROM type_registration r JOIN type_registration_contributor c ON c.registration=r.reference WHERE r.source_application=$1 AND c.principal=$2`, ref, testPrincipal(t, tokenMakerCheckerA).ID), tc.types)
			requireEqual(t, "versions", scalarInt(t, s.store, "SELECT count(*) FROM party_profile_version WHERE party=$1", app.Party), tc.versions)
			requireEqual(t, "pending PAYE", scalarInt(t, s.store, "SELECT count(*) FROM type_registration WHERE source_application=$1 AND type='paye' AND state='pending'", ref), tc.types)
		})
	}
}

func e14nAddContributor(t *testing.T, s *testServer, ref string) {
	t.Helper()
	if err := addContributor(t.Context(), s.store, ref, string(testPrincipal(t, tokenMakerCheckerA).ID)); err != nil {
		t.Fatal(err)
	}
}

func e14nCheckReview(t *testing.T, s *testServer, partyRef, ref string) {
	t.Helper()
	for _, step := range []struct {
		token  string
		docs   []string
		status int
	}{
		{tokenMakerCheckerA, []string{e2mReviewEvidence}, http.StatusForbidden},
		{tokenCheckerA, nil, http.StatusUnprocessableEntity},
	} {
		assertStatus(t, e2mApproveWithEvidence(t, s, step.token, ref, step.docs), step.status)
		e2mAssertPendingOldValue(t, s, partyRef, ref)
		requireEqual(t, "clearances", scalarInt(t, s.store, "SELECT count(*) FROM history_record WHERE target=$1 AND action=$2", ref, ActionTierCleared), 0)
	}
	assertStatus(t, e2mApproveWithEvidence(t, s, tokenCheckerA, ref, []string{e2mReviewEvidence}), http.StatusOK)
	e2mAssertRouteClearance(t, s, ref, ClearanceSourceIndependentReview, "principal-checker-a", []string{e2mReviewEvidence})
}
