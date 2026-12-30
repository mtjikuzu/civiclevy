package payments

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestRefundDecisionRequestValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		req        RefundDecisionRequest
		pointer    string
		reason     string
		wantIssues int
	}{
		{"approve", RefundDecisionRequest{Decision: RefundDecisionApprove, Rationale: " checked "}, "", "", 0},
		{"amount on approval", RefundDecisionRequest{Decision: RefundDecisionApprove, Rationale: "checked", Amount: "10"}, refundAmountPointer, string(domain.ReasonReducedAmountInvalid), 1},
		{"reject", RefundDecisionRequest{Decision: RefundDecisionReject, Rationale: "not refundable"}, "", "", 0},
		{"return", RefundDecisionRequest{Decision: RefundDecisionReturnForInformation, Rationale: "need docs"}, "", "", 0},
		{"unknown", RefundDecisionRequest{Decision: "increase", Rationale: "less"}, refundDecisionPointer, refundReasonDecisionUnknown, 1},
		{"blank decision", RefundDecisionRequest{Decision: " ", Rationale: "ok"}, refundDecisionPointer, refundReasonDecisionUnknown, 1},
		{"blank rationale", RefundDecisionRequest{Decision: RefundDecisionApprove, Rationale: " "}, refundRationalePointer, refundReasonRationaleRequired, 1},
		{"both invalid", RefundDecisionRequest{}, refundDecisionPointer, refundReasonDecisionUnknown, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			decision, rationale, err := validateRefundDecisionRequest(tc.req)
			if tc.wantIssues == 0 {
				if err != nil || decision != strings.TrimSpace(tc.req.Decision) ||
					rationale != strings.TrimSpace(tc.req.Rationale) {
					t.Fatalf("validated = %q %q %v", decision, rationale, err)
				}
				return
			}
			var validation *payoutValidationError
			if !errors.As(err, &validation) || len(validation.Issues) != tc.wantIssues ||
				validation.Issues[0].Pointer != tc.pointer || validation.Issues[0].Reason != tc.reason {
				t.Fatalf("validation = %#v, %v", validation, err)
			}
		})
	}
}

func TestRefundRecommendationRequestValidation(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", " ", "\t"} {
		_, err := validateRefundRecommendationRequest(RefundRecommendationRequest{Rationale: raw})
		var validation *payoutValidationError
		if !errors.As(err, &validation) || len(validation.Issues) != 1 ||
			validation.Issues[0].Pointer != refundRationalePointer ||
			validation.Issues[0].Reason != refundReasonRationaleRequired {
			t.Fatalf("blank rationale %q = %#v, %v", raw, validation, err)
		}
	}
	if got, err := validateRefundRecommendationRequest(RefundRecommendationRequest{Rationale: " why "}); err != nil || got != "why" {
		t.Fatalf("recommendation rationale = %q, %v", got, err)
	}
}

func TestRefundApprovalVotesResetAtRecommendationAndReturn(t *testing.T) {
	t.Parallel()
	decisions := []refundClaimDecision{
		{Decision: refundDecisionRecommend, Actor: "officer-1", Role: RoleRefundOfficer},
		{Decision: RefundDecisionApprove, Actor: "approver-1", Role: RoleRefundApprover},
		{Decision: RefundDecisionReturnForInformation, Actor: "supervisor-1", Role: "supervisor"},
		{Decision: refundDecisionRecommend, Actor: "officer-2", Role: RoleRefundOfficer},
		{Decision: RefundDecisionApprove, Actor: "approver-2", Role: RoleRefundApprover},
	}
	votes := refundApprovalVotes(decisions)
	if len(votes) != 1 || votes[0].Signer != "approver-2" || votes[0].Role != RoleRefundApprover {
		t.Fatalf("votes after return = %+v", votes)
	}
	if !refundActorVoted(decisions, "approver-1") || refundActorVoted(decisions[:1], "officer-1") {
		t.Fatal("voted check did not separate recommendations from votes")
	}
}

func TestRefundDecisionPayloadAndReturnState(t *testing.T) {
	t.Parallel()
	decided := RefundClaim{Reference: "RFC-1", State: refundPendingApproval}
	payload := refundDecidedPayload(decided, RefundDecisionApprove, "checked",
		approval.Progress{NextRole: "supervisor", Remaining: 1})
	if payload.SchemaID != SchemaRefundClaimDecided || payload.SchemaVersion != 1 ||
		payload.NextRole != "supervisor" || payload.Remaining != 1 {
		t.Fatalf("pending payload = %+v", payload)
	}
	decided.State = refundApproved
	payload = refundDecidedPayload(decided, RefundDecisionApprove, "checked", approval.Progress{Complete: true})
	if payload.NextRole != "" || payload.Remaining != 0 {
		t.Fatalf("complete payload = %+v", payload)
	}
	if refundReturnState(RefundClaim{}, "") != refundReserved ||
		refundReturnState(RefundClaim{}, "green") != refundReserved {
		t.Fatal("reserved claim did not return to reserved")
	}
	if refundReturnState(RefundClaim{CreditReference: "CR-1"}, "") != refundVerifying {
		t.Fatal("held claim did not return to held verifying")
	}
	for _, lane := range []string{"amber", "red"} {
		if refundReturnState(RefundClaim{}, lane) != refundVerifying {
			t.Fatalf("%s risk claim did not return to verifying", lane)
		}
	}
	claim := RefundClaim{State: refundPendingApproval}
	applyRefundApprovalProgress(&claim, approval.Progress{NextRole: "supervisor", Remaining: 1})
	if claim.NextRole != "supervisor" || claim.Remaining != 1 {
		t.Fatalf("progress applied = %+v", claim)
	}
	claim.State = refundApproved
	applyRefundApprovalProgress(&claim, approval.Progress{NextRole: "supervisor"})
	if claim.NextRole != "supervisor" {
		t.Fatal("progress applied to a decided claim")
	}
}

func TestRefundDecisionInsertMapsDuplicateVote(t *testing.T) {
	t.Parallel()
	confirm := &pgconn.PgError{Code: "23505", ConstraintName: refundDecisionVoteKey}
	fields, ok := api.ConflictFields(refundDecisionInsertError(confirm))
	if !ok || api.Status(refundDecisionInsertError(confirm)) != http.StatusConflict ||
		fields[0].Reason != string(domain.ReasonAlreadyVoted) {
		t.Fatalf("duplicate vote mapping = %v", fields)
	}
	other := errors.New("other")
	if refundDecisionInsertError(nil) != nil || !errors.Is(refundDecisionInsertError(other), other) {
		t.Fatal("non-duplicate error was rewritten")
	}
}

func TestRefundApprovalAccessAndRolesReadPackBands(t *testing.T) {
	t.Parallel()
	pack := approvalTestPack(t)
	roles := refundApprovalRoles(pack)
	if len(roles) != 2 || roles[0] != RoleRefundApprover || roles[1] != "supervisor" {
		t.Fatalf("decision roles = %v", roles)
	}
	if access := refundDecisionAccess(pack); len(access.Roles) != 2 || !access.SeparationOfDuty {
		t.Fatalf("decision access = %+v", access)
	}
	if access := refundRecommendationAccess(pack); len(access.Roles) != 1 || access.Roles[0] != RoleRefundOfficer {
		t.Fatalf("recommendation access = %+v", access)
	}
	if access := refundRecommendationAccess(nil); len(access.Roles) != 1 || access.Roles[0] != RoleRefundOfficer {
		t.Fatalf("nil pack recommendation access = %+v", access)
	}
	if refundApprovalRoles(nil) != nil || refundApprovalRoles(&countrypack.Pack{}) != nil {
		t.Fatal("nil or missing approval pack produced roles")
	}
	chainPack := approvalTestPack(t)
	chainPack.Payments.Approvals[approvalTestRefundKind] = countrypack.ApprovalSchedule{
		Chain: []approval.Level{{Role: RoleRefundApprover, Minimum: 1}},
	}
	if roles := refundApprovalRoles(chainPack); len(roles) != 1 || roles[0] != RoleRefundApprover {
		t.Fatalf("chain approval roles = %v", roles)
	}
}

func TestRefundOfficerRolePicksMatchingPermissionRole(t *testing.T) {
	t.Parallel()
	pack := approvalTestPack(t)
	actor := auth.Principal{ID: "officer", Roles: []auth.Role{auth.Role(RoleRefundOfficer)}}
	if got := refundOfficerRole(pack, actor); got != RoleRefundOfficer {
		t.Fatalf("officer role = %q", got)
	}
	if got := refundOfficerRole(nil, actor); got != "" {
		t.Fatalf("nil pack role = %q", got)
	}
	if got := refundOfficerRole(pack, auth.Principal{ID: "other", Roles: []auth.Role{auth.Role(RolePaymentsOfficer)}}); got != "" {
		t.Fatalf("non-officer role = %q", got)
	}
}

func TestRefundApprovalServicesRequireDependencies(t *testing.T) {
	t.Parallel()
	var missing refundClaims
	if _, err := missing.recommend(t.Context(), auth.Principal{},
		"RFC-1", RefundRecommendationRequest{Rationale: "why"}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil service recommend = %v", err)
	}
	if _, err := missing.decide(t.Context(), auth.Principal{}, "RFC-1",
		RefundDecisionRequest{Decision: RefundDecisionApprove, Rationale: "why"}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil service decide = %v", err)
	}
	if _, err := missing.recordVerificationOutcome(t.Context(), auth.Principal{}, "RFC-1",
		RefundVerificationOutcomeRequest{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil service verification outcome = %v", err)
	}
	if _, err := missing.overrideRefundLane(t.Context(), auth.Principal{}, "RFC-1",
		RefundLaneOverrideRequest{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil service lane override = %v", err)
	}
}
