package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	payoutLinkRecorderID   = "link-officer-1"
	payoutLinkApproverID   = "link-officer-2"
	payoutLinkOffice       = "A"
	payoutLinkSecondPayer  = "taxpayer-linked"
	payoutLinkUnknownAcct  = "payout-missing"
	payoutLinkBodyTemplate = `{"account_reference":%q,"taxpayers":[%q,%q]}`
)

func payoutLinkOfficer(id string) auth.Principal {
	return auth.Principal{
		ID: domain.PrincipalID(id), Roles: []auth.Role{auth.Role(RolePaymentsOfficer)},
		Office: payoutLinkOffice, Offices: []auth.Office{payoutLinkOffice},
	}
}

func payoutLinkRequest(account string, taxpayers ...string) CreatePayoutAccountLinkRequest {
	return CreatePayoutAccountLinkRequest{AccountReference: account, Taxpayers: taxpayers}
}

func assertSharedPayoutRule(t *testing.T, score RefundRiskScore, want bool) {
	t.Helper()
	for _, rule := range score.Rules {
		if rule.Kind == "shared_payout_account" {
			if rule.Fired != want {
				t.Fatalf("shared_payout_account fired = %t, want %t: %+v", rule.Fired, want, score.Rules)
			}
			return
		}
	}
	t.Fatalf("shared_payout_account rule missing: %+v", score.Rules)
}

func openRiskClaimFor(t *testing.T, env *riskClaimEnv, account string) RefundClaim {
	t.Helper()
	body := fmt.Sprintf(`{"amount":%q,"payout_account_reference":%q}`, riskClaimTestAmount, account)
	rec := payoutHTTP(t, env.handler, payoutOwner(), http.MethodPost, refundTestPath, body)
	var claim RefundClaim
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &claim) != nil {
		t.Fatalf("open claim for %s = %d %s", account, rec.Code, rec.Body)
	}
	return claim
}

func createLinkedCompanyAccount(t *testing.T, env *riskClaimEnv, taxpayer string) PayoutAccount {
	t.Helper()
	account, err := env.svc.Create(context.Background(), payoutOwner(), "req-"+taxpayer, CreatePayoutAccountRequest{
		TaxpayerReference: taxpayer, AccountIdentifier: payoutTestIdentifier,
		HolderName: payoutTestHolder, StepUpProof: payoutTestCode,
	})
	if err != nil {
		t.Fatalf("create account for %s = %v", taxpayer, err)
	}
	return account
}

func TestSharedPayoutAccountSuspendsSecondCompanyAndScoresBothRed(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	env.registry.kind = "organisation"
	second := createLinkedCompanyAccount(t, env, "company-b")
	if second.State != PayoutAccountStateSuspended {
		t.Fatalf("second company account state = %q, want suspended", second.State)
	}
	claimA := env.openClaim(t)
	env.confirmReservation(t, claimA)
	scoreA := env.readRiskScore(t, claimA.Reference)
	assertSharedPayoutRule(t, scoreA, true)
	if scoreA.Lane != "red" {
		t.Fatalf("first company claim lane = %q, want red", scoreA.Lane)
	}
	if _, err := env.svc.store.Exec(context.Background(),
		`UPDATE payments.payout_account SET state = 'verified' WHERE reference = $1`,
		second.Reference); err != nil {
		t.Fatal(err)
	}
	env.ledger.balance.Taxpayer = "company-b"
	claimB := openRiskClaimFor(t, env, second.Reference)
	env.confirmReservation(t, claimB)
	scoreB := env.readRiskScore(t, claimB.Reference)
	assertSharedPayoutRule(t, scoreB, true)
	if scoreB.Lane != "red" {
		t.Fatalf("second company claim lane = %q, want red", scoreB.Lane)
	}
}

func TestSharedPayoutAccountUsesPackLimitByTaxpayerKind(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	env.registry.kind = "organisation"
	env.svc.pack.Payments.PayoutAccounts.SharedAccountLimits = map[string]int{
		"individual": 1, "organisation": 2,
	}
	if second := createLinkedCompanyAccount(t, env, "company-b"); second.State != PayoutAccountStateUnverified {
		t.Fatalf("second company under limit state = %q", second.State)
	}
	if third := createLinkedCompanyAccount(t, env, "company-c"); third.State != PayoutAccountStateSuspended {
		t.Fatalf("third company over limit state = %q", third.State)
	}
	claim := env.openClaim(t)
	env.confirmReservation(t, claim)
	score := env.readRiskScore(t, claim.Reference)
	assertSharedPayoutRule(t, score, true)
}

func TestLinkedTaxpayersSharePayoutAccountWithoutSuspensionOrRedRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := newRiskClaimEnv(t, nil)
	env.registry.kind = "organisation"
	link, err := env.svc.RecordPayoutAccountLink(ctx, payoutLinkOfficer(payoutLinkRecorderID), "req-link",
		payoutLinkRequest(env.account.Reference, payoutTestTaxpayer, payoutLinkSecondPayer))
	if err != nil || link.State != PayoutAccountLinkStatePending || link.Revision != 1 ||
		link.RecordedBy != payoutLinkRecorderID || !slices.Equal(link.Taxpayers, []string{payoutTestTaxpayer, payoutLinkSecondPayer}) {
		t.Fatalf("recorded link = %+v, %v", link, err)
	}
	approved, err := env.svc.ApprovePayoutAccountLink(ctx,
		payoutLinkOfficer(payoutLinkApproverID), "req-approve", link.Reference)
	if err != nil || approved.State != PayoutAccountLinkStateApproved || approved.Revision != 2 ||
		approved.ApprovedBy != payoutLinkApproverID || approved.ApprovedAt == nil {
		t.Fatalf("approved link = %+v, %v", approved, err)
	}
	second := createLinkedCompanyAccount(t, env, payoutLinkSecondPayer)
	if second.State != PayoutAccountStateUnverified {
		t.Fatalf("linked second account state = %q, want unverified", second.State)
	}
	claim := env.openClaim(t)
	env.confirmReservation(t, claim)
	score := env.readRiskScore(t, claim.Reference)
	assertSharedPayoutRule(t, score, false)
	if score.Lane == "red" {
		t.Fatalf("linked account claim lane = %q, want not red", score.Lane)
	}
}

func TestPayoutAccountLinkApprovalRequiresSecondOfficer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := newRiskClaimEnv(t, nil)
	recorder := payoutLinkOfficer(payoutLinkRecorderID)
	link, err := env.svc.RecordPayoutAccountLink(ctx, recorder, "req-link",
		payoutLinkRequest(env.account.Reference, payoutTestTaxpayer, payoutLinkSecondPayer))
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.svc.ApprovePayoutAccountLink(ctx, recorder, "req-self", link.Reference)
	if conflictReason(err) != domain.ReasonMakerIsApprover {
		t.Fatalf("self approval = %v", err)
	}
	if _, err := env.svc.ApprovePayoutAccountLink(ctx, payoutOwner(), "req-role", link.Reference); conflictReason(err) != domain.ReasonRoleMissing {
		t.Fatalf("roleless approval = %v", err)
	}
	if _, err := env.svc.ApprovePayoutAccountLink(ctx, payoutLinkOfficer(payoutLinkApproverID), "req-missing", "payoutlink-missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing approval = %v", err)
	}
	approved, err := env.svc.ApprovePayoutAccountLink(ctx,
		payoutLinkOfficer(payoutLinkApproverID), "req-approve", link.Reference)
	if err != nil || approved.State != PayoutAccountLinkStateApproved {
		t.Fatalf("second approval = %+v, %v", approved, err)
	}
	if _, err := env.svc.ApprovePayoutAccountLink(ctx,
		payoutLinkOfficer(payoutLinkApproverID), "req-again", link.Reference); conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("repeat approval = %v", err)
	}
}

func TestPayoutAccountLinkPendingApprovalDoesNotLeaveCountOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := newRiskClaimEnv(t, nil)
	env.registry.kind = "organisation"
	if _, err := env.svc.RecordPayoutAccountLink(ctx, payoutLinkOfficer(payoutLinkRecorderID),
		"req-link", payoutLinkRequest(env.account.Reference, payoutTestTaxpayer, payoutLinkSecondPayer)); err != nil {
		t.Fatal(err)
	}
	second := createLinkedCompanyAccount(t, env, payoutLinkSecondPayer)
	if second.State != PayoutAccountStateSuspended {
		t.Fatalf("pending link did not leave count out: state = %q", second.State)
	}
}

func TestPayoutAccountLinkValidationAndOfficeAuthority(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := newRiskClaimEnv(t, nil)
	recorder := payoutLinkOfficer(payoutLinkRecorderID)
	if _, err := env.svc.RecordPayoutAccountLink(ctx, payoutOwner(), "req-role",
		payoutLinkRequest(env.account.Reference, payoutTestTaxpayer, payoutLinkSecondPayer)); conflictReason(err) != domain.ReasonRoleMissing {
		t.Fatalf("roleless record = %v", err)
	}
	withoutOffice := auth.Principal{ID: "officer-no-office", Roles: []auth.Role{auth.Role(RolePaymentsOfficer)}}
	if _, err := env.svc.RecordPayoutAccountLink(ctx, withoutOffice, "req-office",
		payoutLinkRequest(env.account.Reference, payoutTestTaxpayer, payoutLinkSecondPayer)); conflictReason(err) != domain.ReasonOfficeScope {
		t.Fatalf("no-office record = %v", err)
	}
	if _, err := env.svc.RecordPayoutAccountLink(ctx, recorder, "req-missing",
		payoutLinkRequest(" ", payoutTestTaxpayer, payoutLinkSecondPayer)); err == nil {
		t.Fatal("blank account accepted")
	}
	if _, err := env.svc.RecordPayoutAccountLink(ctx, recorder, "req-single",
		payoutLinkRequest(env.account.Reference, payoutTestTaxpayer)); err == nil {
		t.Fatal("single taxpayer accepted")
	}
	if _, err := env.svc.RecordPayoutAccountLink(ctx, recorder, "req-unknown",
		payoutLinkRequest(payoutLinkUnknownAcct, payoutTestTaxpayer, payoutLinkSecondPayer)); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown account link = %v", err)
	}
}

func TestPayoutAccountLinkIncompleteApprovalAndHTTP(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := newRiskClaimEnv(t, func(pack *countrypack.Pack) {
		pack.Payments.Approvals[PayoutAccountLinkApprovalTargetKind] = countrypack.ApprovalSchedule{
			Chain: []approval.Level{{Role: RolePaymentsOfficer, Minimum: 2}},
		}
	})
	recorder := payoutLinkOfficer(payoutLinkRecorderID)
	link, err := env.svc.RecordPayoutAccountLink(ctx, recorder, "req-link",
		payoutLinkRequest(env.account.Reference, payoutTestTaxpayer, payoutLinkSecondPayer))
	if err != nil {
		t.Fatal(err)
	}
	pending, err := env.svc.ApprovePayoutAccountLink(ctx,
		payoutLinkOfficer(payoutLinkApproverID), "req-first", link.Reference)
	if err != nil || pending.State != PayoutAccountLinkStatePending || pending.Revision != 1 {
		t.Fatalf("incomplete approval = %+v, %v", pending, err)
	}
	approved, err := env.svc.ApprovePayoutAccountLink(ctx,
		payoutLinkOfficer("link-officer-3"), "req-second", link.Reference)
	if err != nil || approved.State != PayoutAccountLinkStateApproved || approved.Revision != 2 {
		t.Fatalf("complete approval = %+v, %v", approved, err)
	}
	h := NewPayoutAccountHandler(env.svc)
	assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{
		method: http.MethodGet, path: PayoutAccountLinksPath, status: http.StatusMethodNotAllowed,
	})
	assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{
		method: http.MethodPost, path: PayoutAccountLinksPath, body: "{",
		status: http.StatusBadRequest,
	})
	body := fmt.Sprintf(payoutLinkBodyTemplate, env.account.Reference, payoutTestTaxpayer, payoutLinkSecondPayer)
	rec := payoutHTTP(t, h, recorder, http.MethodPost, PayoutAccountLinksPath, body)
	var httpLink PayoutAccountLink
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &httpLink) != nil ||
		httpLink.State != PayoutAccountLinkStatePending || httpLink.Reference == "" {
		t.Fatalf("HTTP record link = %d %s", rec.Code, rec.Body)
	}
	approvalPath := "/api/v1/payout-account-links/" + httpLink.Reference + "/approval"
	rec = payoutHTTP(t, h, payoutLinkOfficer(payoutLinkApproverID), http.MethodPost, approvalPath, "{}")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"pending"`) {
		t.Fatalf("HTTP first approval = %d %s", rec.Code, rec.Body)
	}
	rec = payoutHTTP(t, h, payoutLinkOfficer("link-officer-3"), http.MethodPost, approvalPath, "{}")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"approved"`) {
		t.Fatalf("HTTP second approval = %d %s", rec.Code, rec.Body)
	}
	assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{
		method: http.MethodGet, path: "/api/v1/payout-account-links/payoutlink-x/approval",
		status: http.StatusMethodNotAllowed,
	})
	assertPayoutHTTPProblem(t, NewPayoutAccountHandler(nil), payoutOwner(), payoutHTTPProblemCase{
		method: http.MethodPost, path: PayoutAccountLinksPath, body: body,
		status: http.StatusServiceUnavailable,
	})
}

func TestPayoutAccountLinkHTTPPrincipalAndDecodeFailures(t *testing.T) {
	t.Parallel()
	h := NewPayoutAccountHandler(nil)
	cases := []struct {
		name, method, path, body string
		actor                    bool
		want                     int
	}{
		{"record missing principal", http.MethodPost, PayoutAccountLinksPath, "{}", false, http.StatusUnauthorized},
		{"record bad json", http.MethodPost, PayoutAccountLinksPath, "{", true, http.StatusBadRequest},
		{"approval missing principal", http.MethodPost, "/api/v1/payout-account-links/link-1/approval", "", false, http.StatusUnauthorized},
		{"approval method", http.MethodGet, "/api/v1/payout-account-links/link-1/approval", "", false, http.StatusMethodNotAllowed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, strings.NewReader(tc.body))
			if tc.actor {
				req = req.WithContext(auth.WithPrincipal(req.Context(), payoutOwner()))
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}
