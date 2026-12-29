package payments

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	agencyClaimTestEvidence = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	agencyClaimTestAgency   = "example_agency"
	agencyClaimTestTaxpayer = "taxpayer-1"
	agencyClaimTestBasis    = "statute 1"
	agencyClaimTestAmount   = "125.00"
)

func agencyClaimTestPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	return pack
}

func validAgencyClaimRequest() CreateAgencyClaimRequest {
	return CreateAgencyClaimRequest{
		Agency: agencyClaimTestAgency, TaxpayerReference: agencyClaimTestTaxpayer,
		AmountOutstanding: agencyClaimTestAmount, Basis: agencyClaimTestBasis,
		EvidenceSHA256: agencyClaimTestEvidence,
	}
}

func TestValidateAgencyClaimFields(t *testing.T) {
	t.Parallel()
	pack := agencyClaimTestPack(t)
	valid, issues := validateAgencyClaim(pack, validAgencyClaimRequest())
	if len(issues) != 0 || valid.agency != agencyClaimTestAgency ||
		valid.amountMinor != 12500 || valid.evidenceSHA256 != agencyClaimTestEvidence {
		t.Fatalf("valid claim = %+v, issues %+v", valid, issues)
	}
	upper := validAgencyClaimRequest()
	upper.EvidenceSHA256 = strings.ToUpper(agencyClaimTestEvidence)
	if got, issues := validateAgencyClaim(pack, upper); len(issues) != 0 ||
		got.evidenceSHA256 != agencyClaimTestEvidence {
		t.Fatalf("uppercase digest = %+v, %+v", got, issues)
	}
	tests := []struct {
		name    string
		change  func(*CreateAgencyClaimRequest)
		pointer string
		reason  string
	}{
		{"unknown agency", func(r *CreateAgencyClaimRequest) { r.Agency = "unknown_agency" }, agencyClaimAgencyPointer, agencyClaimReasonAgency},
		{"blank agency", func(r *CreateAgencyClaimRequest) { r.Agency = " " }, agencyClaimAgencyPointer, agencyClaimReasonAgency},
		{"blank basis", func(r *CreateAgencyClaimRequest) { r.Basis = "  " }, agencyClaimBasisPointer, agencyClaimReasonBasis},
		{"missing digest", func(r *CreateAgencyClaimRequest) { r.EvidenceSHA256 = "" }, agencyClaimEvidencePointer, agencyClaimReasonEvidence},
		{"short digest", func(r *CreateAgencyClaimRequest) { r.EvidenceSHA256 = "abcd" }, agencyClaimEvidencePointer, agencyClaimReasonEvidence},
		{"non-hex digest", func(r *CreateAgencyClaimRequest) { r.EvidenceSHA256 = strings.Repeat("z", 64) }, agencyClaimEvidencePointer, agencyClaimReasonEvidence},
		{"blank taxpayer", func(r *CreateAgencyClaimRequest) { r.TaxpayerReference = " " }, agencyClaimTaxpayerPointer, agencyClaimReasonMissing},
		{"zero amount", func(r *CreateAgencyClaimRequest) { r.AmountOutstanding = "0.00" }, agencyClaimAmountPointer, agencyClaimReasonAmount},
		{"negative amount", func(r *CreateAgencyClaimRequest) { r.AmountOutstanding = "-1.00" }, agencyClaimAmountPointer, agencyClaimReasonAmount},
		{"malformed amount", func(r *CreateAgencyClaimRequest) { r.AmountOutstanding = "bad" }, agencyClaimAmountPointer, agencyClaimReasonAmount},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := validAgencyClaimRequest()
			tc.change(&req)
			_, issues := validateAgencyClaim(pack, req)
			requireAgencyIssue(t, issues, tc.pointer, tc.reason)
		})
	}
	if _, issues := validateAgencyClaim(nil, validAgencyClaimRequest()); len(issues) == 0 {
		t.Fatal("nil pack accepted a claim")
	}
}

func requireAgencyIssue(t *testing.T, issues []api.FieldError, pointer, reason string) {
	t.Helper()
	if len(issues) != 1 || issues[0].Pointer != pointer || issues[0].Reason != reason {
		t.Fatalf("issues = %+v, want %s %s", issues, pointer, reason)
	}
}

func TestDecideAgencyClaimTransitions(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	proposed := AgencyClaim{
		Reference: "agencyclaim-1", Maker: "officer-1", State: AgencyClaimStateProposed,
		Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	active := proposed
	active.State, active.DecidedBy, active.Revision = AgencyClaimStateActive, "officer-2", 2
	tests := []struct {
		name    string
		current AgencyClaim
		actor   domain.PrincipalID
		req     AgencyClaimDecisionRequest
		state   string
		action  string
	}{
		{"approve", proposed, "officer-2", AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionApprove}, AgencyClaimStateActive, agencyClaimActionApproved},
		{"approve with revision", proposed, "officer-2", AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionApprove, Revision: 1}, AgencyClaimStateActive, agencyClaimActionApproved},
		{"reject", proposed, "officer-2", AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionReject, Reason: "  no basis "}, AgencyClaimStateRejected, agencyClaimActionRejected},
		{"request withdrawal", proposed, "officer-2", AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionWithdraw}, AgencyClaimStateProposed, agencyClaimActionWithdrawalRequested},
		{"confirm withdrawal", func() AgencyClaim {
			c := proposed
			c.WithdrawalRequestedBy = "officer-2"
			return c
		}(), "officer-3", AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionWithdraw}, AgencyClaimStateWithdrawn, agencyClaimActionWithdrawn},
		{"withdraw active", active, "officer-2", AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionWithdraw}, AgencyClaimStateActive, agencyClaimActionWithdrawalRequested},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := decideAgencyClaim(tc.current, tc.actor, tc.req)
			if err != nil || got.state != tc.state || got.action != tc.action {
				t.Fatalf("decision = %+v, %v; want %s %s", got, err, tc.state, tc.action)
			}
		})
	}
}

func TestDecideAgencyClaimRefusals(t *testing.T) {
	t.Parallel()
	proposed := AgencyClaim{
		Reference: "agencyclaim-1", Maker: "officer-1", State: AgencyClaimStateProposed, Revision: 1,
	}
	pending := proposed
	pending.WithdrawalRequestedBy = "officer-2"
	active := proposed
	active.State, active.DecidedBy, active.Revision = AgencyClaimStateActive, "officer-2", 2
	withdrawn := active
	withdrawn.State = AgencyClaimStateWithdrawn
	tests := []struct {
		name   string
		claim  AgencyClaim
		actor  domain.PrincipalID
		req    AgencyClaimDecisionRequest
		status int
		reason domain.Code
	}{
		{"maker approves", proposed, "officer-1", AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionApprove}, http.StatusForbidden, domain.ReasonMakerIsApprover},
		{"maker rejects", proposed, "officer-1", AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionReject}, http.StatusForbidden, domain.ReasonMakerIsApprover},
		{"requester confirms", pending, "officer-2", AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionWithdraw}, http.StatusForbidden, domain.ReasonMakerIsApprover},
		{"maker confirms withdrawal", pending, "officer-1", AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionWithdraw}, http.StatusForbidden, domain.ReasonMakerIsApprover},
		{"approve active", active, "officer-3", AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionApprove}, http.StatusConflict, domain.ReasonInvalidState},
		{"approve pending withdrawal", pending, "officer-3", AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionApprove}, http.StatusConflict, domain.ReasonInvalidState},
		{"reject pending withdrawal", pending, "officer-3", AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionReject}, http.StatusConflict, domain.ReasonInvalidState},
		{"withdraw terminal", withdrawn, "officer-3", AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionWithdraw}, http.StatusConflict, domain.ReasonInvalidState},
		{"stale revision", proposed, "officer-2", AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionApprove, Revision: 9}, http.StatusConflict, domain.ReasonRevisionConflict},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := decideAgencyClaim(tc.claim, tc.actor, tc.req)
			requireAgencyConflict(t, err, tc.status, tc.reason)
		})
	}
	invalidCases := []struct {
		req     AgencyClaimDecisionRequest
		pointer string
	}{
		{AgencyClaimDecisionRequest{Decision: "other"}, agencyClaimDecisionPointer},
		{AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionApprove, Revision: -1}, agencyClaimRevisionPointer},
	}
	for _, tc := range invalidCases {
		_, err := decideAgencyClaim(proposed, "officer-2", tc.req)
		var validation *payoutValidationError
		if !errors.As(err, &validation) || len(validation.Issues) != 1 ||
			validation.Issues[0].Pointer != tc.pointer ||
			validation.Issues[0].Reason != agencyClaimReasonField {
			t.Fatalf("invalid decision %+v = %v", tc.req, err)
		}
	}
}

func requireAgencyConflict(t *testing.T, err error, status int, reason domain.Code) {
	t.Helper()
	fields, ok := api.ConflictFields(err)
	if !ok || api.Status(err) != status || len(fields) != 1 || fields[0].Reason != string(reason) {
		t.Fatalf("error = %v, fields %+v; want %d %s", err, fields, status, reason)
	}
}

func TestAgencyClaimRolesAndReference(t *testing.T) {
	t.Parallel()
	refund := auth.Principal{ID: "officer-1", Roles: []auth.Role{"refund_officer"}}
	approver := auth.Principal{ID: "officer-2", Roles: []auth.Role{"refund_approver"}}
	paymentsOfficer := auth.Principal{ID: "officer-3", Roles: []auth.Role{"payments_officer"}}
	applicant := auth.Principal{ID: "applicant", Roles: []auth.Role{"applicant"}}
	anonymous := auth.Principal{}
	if !canRecordAgencyClaim(refund) || canRecordAgencyClaim(approver) || canRecordAgencyClaim(anonymous) {
		t.Fatal("record role check is wrong")
	}
	if !canDecideAgencyClaim(refund) || !canDecideAgencyClaim(approver) ||
		canDecideAgencyClaim(paymentsOfficer) || canDecideAgencyClaim(applicant) {
		t.Fatal("decide role check is wrong")
	}
	if !canReadAgencyClaim(refund) || !canReadAgencyClaim(approver) ||
		!canReadAgencyClaim(paymentsOfficer) || canReadAgencyClaim(applicant) ||
		canReadAgencyClaim(anonymous) {
		t.Fatal("read role check is wrong")
	}
	if ref := newAgencyClaimReference(); !strings.HasPrefix(ref, agencyClaimReferencePrefix) {
		t.Fatalf("reference = %q", ref)
	}
}

func TestAgencyClaimViewRendersAmount(t *testing.T) {
	t.Parallel()
	pack := agencyClaimTestPack(t)
	row := storedAgencyClaim{
		Reference: "agencyclaim-1", Agency: agencyClaimTestAgency, Taxpayer: agencyClaimTestTaxpayer,
		AmountOutstandingMinor: 12500, Basis: agencyClaimTestBasis,
		EvidenceSHA256: agencyClaimTestEvidence, State: AgencyClaimStateProposed,
		Maker: "officer-1", Revision: 1,
	}
	view, err := agencyClaimView(row, pack)
	if err != nil || view.AmountOutstanding != "125.00" || view.TaxpayerReference != agencyClaimTestTaxpayer {
		t.Fatalf("view = %+v, %v", view, err)
	}
	if _, err := agencyClaimView(row, &countrypack.Pack{}); err == nil {
		t.Fatal("view accepted a pack without currency")
	}
}
