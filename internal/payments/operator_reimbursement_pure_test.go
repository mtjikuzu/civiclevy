package payments

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type normalizeOperatorRequestCase struct {
	name       string
	req        CreateOperatorReimbursementRequest
	wantClaims []string
	wantIssue  string
	pointer    string
}

func TestNormalizeOperatorReimbursementRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []normalizeOperatorRequestCase{
		{
			name: "trims account and claims",
			req: CreateOperatorReimbursementRequest{
				PayoutAccountReference: " payout-1 ", Claims: []string{" claim-a ", "claim-b"},
			},
			wantClaims: []string{"claim-a", "claim-b"},
		},
		{
			name: "missing claims",
			req: CreateOperatorReimbursementRequest{
				PayoutAccountReference: "payout-1",
			},
			wantIssue: "claims_required", pointer: "/claims",
		},
		{
			name: "missing account",
			req: CreateOperatorReimbursementRequest{
				PayoutAccountReference: " ", Claims: []string{"claim-a"},
			},
			wantClaims: []string{"claim-a"}, wantIssue: "required",
			pointer: "/payout_account_reference",
		},
		{
			name: "blank claim",
			req: CreateOperatorReimbursementRequest{
				PayoutAccountReference: "payout-1", Claims: []string{" "},
			},
			wantIssue: "claim_required", pointer: "/claims/0",
		},
		{
			name: "duplicate claim",
			req: CreateOperatorReimbursementRequest{
				PayoutAccountReference: "payout-1", Claims: []string{"claim-a", "claim-a"},
			},
			wantClaims: []string{"claim-a"},
			wantIssue:  "claim_duplicated", pointer: "/claims/1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertNormalizeOperatorReimbursement(t, tc)
		})
	}
}

func assertNormalizeOperatorReimbursement(t *testing.T, tc normalizeOperatorRequestCase) {
	t.Helper()
	got, issues := normalizeOperatorReimbursementRequest(tc.req)
	if tc.wantClaims != nil && !equalStrings(got.Claims, tc.wantClaims) {
		t.Errorf("claims = %v, want %v", got.Claims, tc.wantClaims)
	}
	if tc.pointer == "" {
		if len(issues) != 0 {
			t.Fatalf("unexpected issues %v", issues)
		}
		return
	}
	if len(issues) != 1 || issues[0].Pointer != tc.pointer ||
		issues[0].Reason != tc.wantIssue {
		t.Fatalf("issues = %+v, want %s %s", issues, tc.pointer, tc.wantIssue)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestOperatorReimbursementClaimRefusal(t *testing.T) {
	t.Parallel()
	const actor = domain.PrincipalID("operator-one")
	for _, tc := range []struct {
		name  string
		row   storedTouristClaim
		actor domain.PrincipalID
		code  domain.Code
	}{
		{name: "own validated", row: storedTouristClaim{
			OperatorPrincipal: string(actor), State: TouristClaimStateExitValidated, PayoutMode: "operator",
		}, actor: actor},
		{name: "missing mode", row: storedTouristClaim{
			OperatorPrincipal: string(actor), State: TouristClaimStateExitValidated,
		}, actor: actor, code: domain.ReasonInvalidState},
		{name: "other operator", row: storedTouristClaim{
			OperatorPrincipal: "operator-two", State: TouristClaimStateExitValidated,
		}, actor: actor, code: domain.ReasonNotClaimOperator},
		{name: "no owner", row: storedTouristClaim{
			State: TouristClaimStateExitValidated,
		}, actor: actor, code: domain.ReasonNotClaimOperator},
		{name: "already paid", row: storedTouristClaim{
			OperatorPrincipal: string(actor), State: TouristClaimStatePaid,
		}, actor: actor, code: domain.ReasonClaimAlreadyPaid},
		{name: "issued", row: storedTouristClaim{
			OperatorPrincipal: string(actor), State: TouristClaimStateIssued,
		}, actor: actor, code: domain.ReasonExitNotValidated},
		{name: "payout queued", row: storedTouristClaim{
			OperatorPrincipal: string(actor), State: TouristClaimStatePayoutQueued,
		}, actor: actor, code: domain.ReasonExitNotValidated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := operatorReimbursementClaimRefusal(tc.row, tc.actor, "/claims/0")
			if tc.code == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			fields, ok := api.ConflictFields(err)
			if !ok || conflictReason(err) != tc.code || fields[0].Pointer != "/claims/0" {
				t.Fatalf("refusal = %v fields=%+v, want %s at /claims/0", err, fields, tc.code)
			}
		})
	}
}

func TestOperatorReimbursementTotalAndEndToEndID(t *testing.T) {
	t.Parallel()
	total, err := operatorReimbursementTotal([]storedOperatorReimbursementClaim{
		{Claim: "a", AmountMinor: 10000}, {Claim: "b", AmountMinor: 20000},
	})
	if err != nil || total != 30000 {
		t.Fatalf("total = %d, %v", total, err)
	}
	for _, claims := range [][]storedOperatorReimbursementClaim{
		nil,
		{{Claim: "a"}},
		{{Claim: "", AmountMinor: 1}},
		{{Claim: "a", AmountMinor: 2}, {Claim: "b", AmountMinor: int64(^uint64(0) >> 1)}},
	} {
		if _, err := operatorReimbursementTotal(claims); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("invalid claims %v err = %v", claims, err)
		}
	}
	if got := operatorReimbursementEndToEndID("ORR-1"); got != "ORR-1" {
		t.Fatalf("short end to end id = %q", got)
	}
	long := strings.Repeat("x", 40)
	got := operatorReimbursementEndToEndID(long)
	if len(got) != len(operatorReimbursementEndToEndPrefix)+32 || !strings.HasPrefix(got, "ORR-") ||
		got == operatorReimbursementEndToEndID(long+"y") {
		t.Fatalf("long end to end id = %q", got)
	}
}

func TestOperatorReimbursementView(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	row := storedOperatorReimbursement{
		Reference: "ORR-1", State: OperatorReimbursementStatePending,
		Operator: "operator-1", PayoutAccountReference: "payout-1",
		TotalMinor: 60000, Currency: "example", FractionalDigits: 2,
		Revision: 1, CreatedAt: created,
	}
	claims := []storedOperatorReimbursementClaim{
		{Claim: "claim-a", AmountMinor: 10000},
		{Claim: "claim-b", AmountMinor: 20000},
		{Claim: "claim-c", AmountMinor: 30000},
	}
	view, err := operatorReimbursementView(row, claims, "PBT-1")
	if err != nil || view.Total != "600.00" || len(view.Claims) != 3 ||
		view.Claims[2].ClaimReference != "claim-c" || view.Claims[2].Amount != "300.00" ||
		view.PayoutBatchReference != "PBT-1" || view.ConfirmedAt != nil {
		t.Fatalf("view = %+v, %v", view, err)
	}
	confirmedAt := created.Add(time.Hour)
	row.State = OperatorReimbursementStateConfirmed
	row.ConfirmedAt = &confirmedAt
	view, err = operatorReimbursementView(row, claims, "")
	if err != nil || view.ConfirmedAt == nil || !view.ConfirmedAt.Equal(confirmedAt) {
		t.Fatalf("confirmed view = %+v, %v", view, err)
	}
	badRows := []storedOperatorReimbursement{
		func() storedOperatorReimbursement { r := row; r.Reference = ""; return r }(),
		func() storedOperatorReimbursement { r := row; r.State = ""; return r }(),
		func() storedOperatorReimbursement { r := row; r.Operator = ""; return r }(),
		func() storedOperatorReimbursement { r := row; r.PayoutAccountReference = ""; return r }(),
		func() storedOperatorReimbursement { r := row; r.TotalMinor = 0; return r }(),
		func() storedOperatorReimbursement { r := row; r.Revision = 0; return r }(),
		func() storedOperatorReimbursement { r := row; r.Currency = ""; return r }(),
	}
	for i, bad := range badRows {
		if _, err := operatorReimbursementView(bad, claims, "PBT-1"); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("bad row %d err = %v", i, err)
		}
	}
	for _, badClaims := range [][]storedOperatorReimbursementClaim{
		nil,
		{{Claim: "", AmountMinor: 1}},
		{{Claim: "claim-a", AmountMinor: 0}},
		{{Claim: "claim-a", AmountMinor: 10000}},
		{{Claim: "claim-a", AmountMinor: 60000}, {Claim: "claim-b", AmountMinor: 1}},
	} {
		if _, err := operatorReimbursementView(row, badClaims, "PBT-1"); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("bad claims %v err = %v", badClaims, err)
		}
	}
}

func TestOperatorReimbursementCommissionIssue(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	capValue := pack.Payments.TouristRefunds.MaximumOperatorCommission
	if _, above, err := operatorReimbursementCommissionIssue("0.10", capValue); err != nil || above {
		t.Fatalf("at cap issue = %v, %v", above, err)
	}
	issue, above, err := operatorReimbursementCommissionIssue("0.11", capValue)
	if err != nil || !above || issue.Pointer != "/commission" ||
		issue.Reason != "commission_above_cap" {
		t.Fatalf("above cap = %+v %v %v", issue, above, err)
	}
	if _, _, err := operatorReimbursementCommissionIssue("bad", capValue); err == nil {
		t.Fatal("invalid commission accepted")
	}
	if _, _, err := operatorReimbursementCommissionIssue("0.10", domain.Decimal{}); err == nil {
		t.Fatal("invalid commission cap accepted")
	}
}

func TestOperatorReimbursementPayingAccount(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	if got, err := operatorReimbursementPayingAccount(pack); err != nil || got != "refunds" {
		t.Fatalf("paying account = %q, %v", got, err)
	}
	if _, err := operatorReimbursementPayingAccount(nil); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil pack err = %v", err)
	}
}

func TestOperatorReimbursementHandlerGuards(t *testing.T) {
	t.Parallel()
	h := NewOperatorReimbursementHandler(nil, nil, nil)
	actor := auth.Principal{ID: "operator", Roles: []auth.Role{RoleRefundOperator}}
	for _, tc := range []payoutHTTPProblemCase{
		{method: http.MethodGet, path: OperatorReimbursementsPath, status: http.StatusMethodNotAllowed},
		{method: http.MethodPost, path: OperatorReimbursementPath, status: http.StatusMethodNotAllowed},
		{method: http.MethodPost, path: OperatorReimbursementsPath, status: http.StatusServiceUnavailable},
		{method: http.MethodGet, path: OperatorReimbursementPath, status: http.StatusServiceUnavailable},
	} {
		assertPayoutHTTPProblem(t, h, actor, tc)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		OperatorReimbursementsPath, strings.NewReader("{}"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous create = %d", rec.Code)
	}
}

func TestOperatorReimbursementClaimAmountsPackGuards(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	rows := map[string]storedTouristClaim{
		"claim-a": {
			OperatorPrincipal: "operator", State: TouristClaimStateExitValidated, PayoutMode: "operator",
			Currency: pack.Currency, FractionalDigits: pack.FractionalDigits,
		},
		"claim-b": {
			OperatorPrincipal: "operator", State: TouristClaimStateExitValidated, PayoutMode: "operator",
			Currency: "other", FractionalDigits: pack.FractionalDigits,
		},
	}
	if _, _, err := operatorReimbursementClaimAmounts(t.Context(), nil, nil,
		[]string{"claim-a"}, rows, "operator"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil pack err = %v", err)
	}
	if _, _, err := operatorReimbursementClaimAmounts(t.Context(), nil, pack,
		nil, rows, "operator"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty claims err = %v", err)
	}
	if _, _, err := operatorReimbursementClaimAmounts(context.Background(), nil, pack,
		[]string{"claim-b"}, rows, "operator"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("wrong currency err = %v", err)
	}
}
