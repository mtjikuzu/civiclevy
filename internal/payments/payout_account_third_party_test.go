package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	thirdPartyRecorderID = "principal-third-party-recorder"
	thirdPartyFirstID    = "principal-third-party-first"
	thirdPartySecondID   = "principal-third-party-second"
	thirdPartyHolderName = "Estate of Ada Lovelace"
	thirdPartyBranch     = "A"
)

func thirdPartyOfficer(id string) auth.Principal {
	return auth.Principal{
		ID: domain.PrincipalID(id), Roles: []auth.Role{auth.Role(RolePaymentsOfficer)},
		Office: auth.Office(thirdPartyBranch), Offices: []auth.Office{thirdPartyBranch},
	}
}

func thirdPartyRequest() CreatePayoutAccountRequest {
	return CreatePayoutAccountRequest{
		TaxpayerReference: payoutTestTaxpayer,
		AccountIdentifier: payoutTestIdentifier,
		HolderName:        thirdPartyHolderName,
		Basis:             "estate",
		EvidenceSHA256:    payoutCheckTestDigest,
	}
}

func thirdPartyApprovalPath(reference string) string {
	return "/api/v1/payout-accounts/" + reference + "/third-party-approval"
}

func TestThirdPartyPayoutAccountNeedsTwoApprovalsBeforeVerification(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	svc := payoutTestService(t, payoutRegistry(), payoutTestStepUp{valid: payoutTestCode})
	recorder := thirdPartyOfficer(thirdPartyRecorderID)
	account, err := svc.Create(ctx, recorder, "req-record", thirdPartyRequest())
	if err != nil {
		t.Fatal(err)
	}
	assertStoredThirdPartyAccount(t, svc, account)
	assertFourthThirdPartyRefusals(t, svc, recorder, account)
	first := thirdPartyOfficer(thirdPartyFirstID)
	second := thirdPartyOfficer(thirdPartySecondID)
	pending, err := svc.ApproveThirdParty(ctx, first, "req-first", account.Reference)
	if err != nil || pending.ThirdPartyApprovalState != ThirdPartyApprovalPending {
		t.Fatalf("first approval = %+v, %v", pending, err)
	}
	assertDuplicateAndVerifyRefusal(t, svc, first, account.Reference)
	approved, err := svc.ApproveThirdParty(ctx, second, "req-second", account.Reference)
	if err != nil || approved.ThirdPartyApprovalState != ThirdPartyApprovalApproved || approved.Revision != 2 {
		t.Fatalf("second approval = %+v, %v", approved, err)
	}
	read, err := svc.Get(ctx, payoutOwner(), "req-read", account.Reference)
	if err != nil || read.ThirdPartyBasis != "estate" || read.ThirdPartyApprovalState != ThirdPartyApprovalApproved {
		t.Fatalf("approved read = %+v, %v", read, err)
	}
	if _, err := svc.ApproveThirdParty(ctx, first, "req-late", account.Reference); conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("approval after closed review = %v", err)
	}
	verifyApprovedThirdParty(t, svc, first, second, account.Reference)
}

func assertStoredThirdPartyAccount(t *testing.T, svc *PayoutAccountService, account PayoutAccount) {
	t.Helper()
	if account.State != PayoutAccountStateUnverified || account.ThirdPartyBasis != "estate" ||
		account.ThirdPartyApprovalState != ThirdPartyApprovalPending || account.Revision != 1 {
		t.Fatalf("created third-party account = %+v", account)
	}
	var maker, state string
	err := svc.store.QueryRow(t.Context(), `SELECT maker, state
		FROM payments.approval WHERE target_kind = $1 AND target_reference = $2`,
		ThirdPartyApprovalTargetKind, account.Reference).Scan(&maker, &state)
	if err != nil || maker != thirdPartyRecorderID || state != ApprovalOpen {
		t.Fatalf("third-party approval = %q %q, %v", maker, state, err)
	}
}

func assertFourthThirdPartyRefusals(t *testing.T, svc *PayoutAccountService,
	recorder auth.Principal, account PayoutAccount,
) {
	t.Helper()
	ctx := t.Context()
	if _, err := svc.ApproveThirdParty(ctx, recorder, "req-self", account.Reference); conflictReason(err) != domain.ReasonMakerIsApprover {
		t.Fatalf("recorder self approval = %v", err)
	}
	owner := payoutOwner()
	if _, err := svc.ApproveThirdParty(ctx, owner, "req-role", account.Reference); conflictReason(err) != domain.ReasonRoleMissing {
		t.Fatalf("roleless approval = %v", err)
	}
	if _, err := svc.ApproveThirdParty(ctx, recorder, "req-missing", "payout-missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing account approval = %v", err)
	}
	normal := createPayoutTestAccount(t, svc)
	if _, err := svc.ApproveThirdParty(ctx, thirdPartyOfficer(thirdPartyFirstID), "req-normal", normal.Reference); conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("approval on taxpayer account = %v", err)
	}
}

func assertDuplicateAndVerifyRefusal(t *testing.T, svc *PayoutAccountService,
	first auth.Principal, reference string,
) {
	t.Helper()
	ctx := t.Context()
	if _, err := svc.ApproveThirdParty(ctx, first, "req-dup", reference); conflictReason(err) != domain.ReasonAlreadyVoted {
		t.Fatalf("duplicate approval = %v", err)
	}
	_, err := svc.Verify(ctx, first, "req-early", reference, payoutVerificationRequest(""))
	if conflictReason(err) != domain.ReasonThirdPartyNotAllowed {
		t.Fatalf("verification before approval = %v", err)
	}
}

func verifyApprovedThirdParty(t *testing.T, svc *PayoutAccountService,
	first, second auth.Principal, reference string,
) {
	t.Helper()
	ctx := t.Context()
	recorded, err := svc.Verify(ctx, first, "req-verify-1", reference, payoutVerificationRequest(""))
	if err != nil || recorded.State != PayoutAccountStateVerifying {
		t.Fatalf("record after approvals = %+v, %v", recorded, err)
	}
	verified, err := svc.Verify(ctx, second, "req-verify-2", reference, payoutVerificationRequest(PayoutAccountStateVerified))
	if err != nil || verified.State != PayoutAccountStateVerified {
		t.Fatalf("confirm after approvals = %+v, %v", verified, err)
	}
	assertThirdPartyVotes(t, svc, reference)
}

func assertThirdPartyVotes(t *testing.T, svc *PayoutAccountService, reference string) {
	t.Helper()
	var votes int
	err := svc.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.approval_vote v
		JOIN payments.approval a ON a.id = v.approval_id
		WHERE a.target_kind = $1 AND a.target_reference = $2`,
		ThirdPartyApprovalTargetKind, reference).Scan(&votes)
	if err != nil || votes != 2 {
		t.Fatalf("third-party votes = %d, %v", votes, err)
	}
}

func TestThirdPartyRegistrationOnlineRefused(t *testing.T) {
	t.Parallel()
	svc := payoutTestService(t, payoutRegistry(), payoutTestStepUp{valid: payoutTestCode})
	h := NewPayoutAccountHandler(svc)
	body := `{"taxpayer_reference":"taxpayer-1","account_identifier":"PAYOUT000001","holder_name":"Estate of Ada Lovelace","step_up_proof":"123456","basis":"estate","evidence_sha256":"` + payoutCheckTestDigest + `"}`
	rec := payoutHTTP(t, h, payoutOwner(), http.MethodPost, PayoutAccountsPath, body)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), string(domain.ReasonThirdPartyNotAllowed)) {
		t.Fatalf("online third-party registration = %d %s", rec.Code, rec.Body.String())
	}
	_, err := svc.Create(t.Context(), payoutOwner(), "req-online", thirdPartyRequest())
	if conflictReason(err) != domain.ReasonThirdPartyNotAllowed {
		t.Fatalf("online third-party service = %v", err)
	}
}

func TestThirdPartyBranchRegistrationValidation(t *testing.T) {
	t.Parallel()
	svc := payoutTestService(t, payoutRegistry(), payoutTestStepUp{valid: payoutTestCode})
	recorder := thirdPartyOfficer(thirdPartyRecorderID)
	cases := []struct {
		name     string
		actor    auth.Principal
		mutate   func(*CreatePayoutAccountRequest)
		pointer  string
		reason   string
		wantCode domain.Code
	}{
		{name: "missing basis", actor: recorder, mutate: func(r *CreatePayoutAccountRequest) { r.Basis = " " },
			pointer: payoutBasisPointer, reason: reasonBasisRequired},
		{name: "unknown basis", actor: recorder, mutate: func(r *CreatePayoutAccountRequest) { r.Basis = "gift" },
			pointer: payoutBasisPointer, reason: reasonBasisRequired},
		{name: "missing evidence", actor: recorder, mutate: func(r *CreatePayoutAccountRequest) { r.EvidenceSHA256 = "" },
			pointer: payoutVerificationEvidencePointer, reason: "evidence_required"},
		{name: "no branch office", actor: auth.Principal{ID: "principal-no-office", Roles: []auth.Role{auth.Role(RolePaymentsOfficer)}},
			wantCode: domain.ReasonOfficeScope},
		{name: "staff owns holder", actor: recorder, mutate: func(r *CreatePayoutAccountRequest) { r.HolderName = payoutTestHolder },
			wantCode: domain.ReasonOwnerOnly},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := thirdPartyRequest()
			if tc.mutate != nil {
				tc.mutate(&req)
			}
			_, err := svc.Create(t.Context(), tc.actor, "req-invalid", req)
			if tc.pointer != "" {
				assertPayoutRefusal(t, err, "validation", tc.pointer, tc.reason, "")
				return
			}
			if got := conflictReason(err); got != tc.wantCode {
				t.Fatalf("reason = %q, err = %v; want %q", got, err, tc.wantCode)
			}
		})
	}
}

func TestThirdPartyApprovalHTTP(t *testing.T) {
	t.Parallel()
	svc := payoutTestService(t, payoutRegistry(), payoutTestStepUp{valid: payoutTestCode})
	h := NewPayoutAccountHandler(svc)
	recorder := thirdPartyOfficer(thirdPartyRecorderID)
	account, err := svc.Create(t.Context(), recorder, "req-record", thirdPartyRequest())
	if err != nil {
		t.Fatal(err)
	}
	path := thirdPartyApprovalPath(account.Reference)
	firstRec := payoutHTTP(t, h, thirdPartyOfficer(thirdPartyFirstID), http.MethodPost, path, "")
	if firstRec.Code != http.StatusOK || !strings.Contains(firstRec.Body.String(), `"third_party_approval_state":"pending"`) {
		t.Fatalf("first HTTP approval = %d %s", firstRec.Code, firstRec.Body.String())
	}
	secondRec := payoutHTTP(t, h, thirdPartyOfficer(thirdPartySecondID), http.MethodPost, path, "")
	if secondRec.Code != http.StatusOK || !strings.Contains(secondRec.Body.String(), `"third_party_approval_state":"approved"`) {
		t.Fatalf("second HTTP approval = %d %s", secondRec.Code, secondRec.Body.String())
	}
	var body PayoutAccount
	if err := json.Unmarshal(secondRec.Body.Bytes(), &body); err != nil || body.ThirdPartyApprovalState != ThirdPartyApprovalApproved {
		t.Fatalf("second approval body = %s, %v", secondRec.Body.String(), err)
	}
	assertPayoutHTTPProblem(t, h, recorder, payoutHTTPProblemCase{
		method: http.MethodGet, path: path, status: http.StatusMethodNotAllowed,
	})
	assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{
		method: http.MethodPost, path: path,
		status: http.StatusForbidden, reason: "role_missing",
	})
}

func TestThirdPartyCreateServiceErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service := payoutServiceFactory(t)
	svc := service(payoutRegistry(), payoutTestStepUp{valid: payoutTestCode})
	recorder := thirdPartyOfficer(thirdPartyRecorderID)
	boom := errors.New("registry failed")
	namesBad := service(&payoutTestRegistry{owner: payoutTestOwner, namesErr: boom}, payoutTestStepUp{valid: payoutTestCode})
	if _, err := namesBad.Create(ctx, recorder, "req", thirdPartyRequest()); !errors.Is(err, boom) {
		t.Fatalf("holder names error = %v", err)
	}
	recorderRequest := thirdPartyRequest()
	packNoBases := svc.pack
	saved := packNoBases.Payments.PayoutAccounts.ThirdPartyBases
	packNoBases.Payments.PayoutAccounts.ThirdPartyBases = nil
	_, err := svc.Create(ctx, recorder, "req", recorderRequest)
	assertPayoutRefusal(t, err, "validation", payoutBasisPointer, reasonBasisRequired, "")
	packNoBases.Payments.PayoutAccounts.ThirdPartyBases = saved
	missingSchedule := payoutTestService(t, payoutRegistry(), payoutTestStepUp{valid: payoutTestCode})
	delete(missingSchedule.pack.Payments.Approvals, ThirdPartyApprovalTargetKind)
	if _, err := missingSchedule.Create(ctx, recorder, "req", thirdPartyRequest()); err == nil {
		t.Fatal("third-party account created without approval schedule")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := svc.ApproveThirdParty(cancelled, recorder, "req", "payout-missing"); err == nil {
		t.Fatal("cancelled approval succeeded")
	}
}
