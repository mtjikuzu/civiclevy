package payments

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const payoutTestDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestTouristPayoutPlanForModes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode string
		plan touristPayoutPlan
		ok   bool
	}{
		{countrypack.TouristRefundPayoutCard, touristPayoutPlan{evidence: true, confirmPaid: true}, true},
		{countrypack.TouristRefundPayoutCashDesk, touristPayoutPlan{evidence: true, confirmPaid: true}, true},
		{countrypack.TouristRefundPayoutBankTransfer, touristPayoutPlan{account: true}, true},
		{countrypack.TouristRefundPayoutOperator, touristPayoutPlan{account: true}, true},
		{"other", touristPayoutPlan{}, false},
	} {
		got, ok := touristPayoutPlanFor(tc.mode)
		if ok != tc.ok || got != tc.plan {
			t.Errorf("%s: plan = %+v ok=%t, want %+v ok=%t", tc.mode, got, ok, tc.plan, tc.ok)
		}
	}
}

func TestValidateTouristPayoutRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		mode    string
		req     TouristPayoutRequest
		want    TouristPayoutRequest
		pointer string
		reason  string
	}{
		{"card evidence", countrypack.TouristRefundPayoutCard,
			TouristPayoutRequest{EvidenceSHA256: " " + strings.ToUpper(payoutTestDigest) + " "},
			TouristPayoutRequest{EvidenceSHA256: payoutTestDigest}, "", ""},
		{"card missing evidence", countrypack.TouristRefundPayoutCard, TouristPayoutRequest{},
			TouristPayoutRequest{}, "/evidence_sha256", "evidence_required"},
		{"card bad evidence", countrypack.TouristRefundPayoutCard,
			TouristPayoutRequest{EvidenceSHA256: "abc"}, TouristPayoutRequest{EvidenceSHA256: ""},
			"/evidence_sha256", "evidence_required"},
		{"cash evidence", countrypack.TouristRefundPayoutCashDesk,
			TouristPayoutRequest{EvidenceSHA256: payoutTestDigest},
			TouristPayoutRequest{EvidenceSHA256: payoutTestDigest}, "", ""},
		{"bank account", countrypack.TouristRefundPayoutBankTransfer,
			TouristPayoutRequest{PayoutAccountReference: " payout-1 "},
			TouristPayoutRequest{PayoutAccountReference: "payout-1"}, "", ""},
		{"bank missing account", countrypack.TouristRefundPayoutBankTransfer,
			TouristPayoutRequest{}, TouristPayoutRequest{}, "/payout_account_reference", "required"},
		{"operator account", countrypack.TouristRefundPayoutOperator,
			TouristPayoutRequest{PayoutAccountReference: "payout-1"},
			TouristPayoutRequest{PayoutAccountReference: "payout-1"}, "", ""},
		{"unknown mode", "other", TouristPayoutRequest{},
			TouristPayoutRequest{}, "/payout_mode", "payout_mode_unknown"},
	} {
		got, issues := validateTouristPayoutRequest(tc.mode, tc.req)
		if got != tc.want {
			t.Errorf("%s: request = %+v, want %+v", tc.name, got, tc.want)
		}
		if tc.pointer == "" && len(issues) != 0 {
			t.Errorf("%s: unexpected issues %v", tc.name, issues)
		}
		if tc.pointer != "" && (len(issues) != 1 || issues[0].Pointer != tc.pointer || issues[0].Reason != tc.reason) {
			t.Errorf("%s: issues = %v, want %s %s", tc.name, issues, tc.pointer, tc.reason)
		}
	}
}

func TestTouristPayingAccount(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	account, err := touristPayingAccount(pack)
	if err != nil || account != "refunds" {
		t.Fatalf("paying account = %q, %v", account, err)
	}
	pack.Accounting.BankAccounts = []countrypack.BankAccount{{Code: "cash", Purpose: "cash_on_hand"}}
	if _, err := touristPayingAccount(pack); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing refund bank err = %v", err)
	}
	if _, err := touristPayingAccount(nil); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil pack err = %v", err)
	}
}

func TestTouristCashCapExceeded(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	for _, tc := range []struct {
		name   string
		pack   *countrypack.Pack
		mode   string
		amount int64
		want   bool
		err    error
	}{
		{"equal cap", pack, countrypack.TouristRefundPayoutCashDesk, 50000, false, nil},
		{"above cap", pack, countrypack.TouristRefundPayoutCashDesk, 50001, true, nil},
		{"below cap", pack, countrypack.TouristRefundPayoutCashDesk, 49999, false, nil},
		{"other mode", pack, countrypack.TouristRefundPayoutCard, 60000, false, nil},
		{"nil pack", nil, countrypack.TouristRefundPayoutCashDesk, 1, false, domain.ErrUnavailable},
	} {
		got, err := touristCashCapExceeded(tc.pack, tc.mode, tc.amount)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("%s: exceeded=%t err=%v, want %t %v", tc.name, got, err, tc.want, tc.err)
		}
	}
	pack.Payments.TouristRefunds.CashCap = "bad"
	if _, err := touristCashCapExceeded(pack, countrypack.TouristRefundPayoutCashDesk, 1); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("bad cap err = %v", err)
	}
}

func TestTouristPayoutRefusalStates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state string
		want  domain.Code
	}{
		{TouristClaimStateExitValidated, ""},
		{TouristClaimStatePaid, domain.ReasonClaimAlreadyPaid},
		{TouristClaimStatePayoutQueued, domain.ReasonInvalidState},
		{TouristClaimStateIssued, domain.ReasonExitNotValidated},
		{TouristClaimStateAtBorder, domain.ReasonExitNotValidated},
		{TouristClaimStateInspectionRequired, domain.ReasonInspectionPending},
		{TouristClaimStateRejectedBorder, domain.ReasonExitNotValidated},
		{TouristClaimStateExpired, domain.ReasonExitNotValidated},
	} {
		err := touristPayoutRefusal(storedTouristClaim{State: tc.state})
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s refused: %v", tc.state, err)
			}
			continue
		}
		if conflictReason(err) != tc.want {
			t.Errorf("%s conflict = %q %v, want %q", tc.state, conflictReason(err), err, tc.want)
		}
	}
}

func TestTouristPayoutEndToEndID(t *testing.T) {
	t.Parallel()
	if got := touristPayoutEndToEndID("RFC-1"); got != "RFC-1" {
		t.Fatalf("short end to end id = %q", got)
	}
	long := strings.Repeat("x", 40)
	got := touristPayoutEndToEndID(long)
	if len(got) != 35 || !strings.HasPrefix(got, "TR-") || got == touristPayoutEndToEndID(long+"y") {
		t.Fatalf("long end to end id = %q", got)
	}
}

func TestTouristClaimPaidPayload(t *testing.T) {
	t.Parallel()
	claim := TouristClaim{Reference: "touristclaim-1", PayoutMode: "card"}
	got := touristClaimPaidPayload(claim, "240.00", "refunds")
	if got.SchemaID != SchemaTouristClaimPaid || got.SchemaVersion != 1 ||
		got.ClaimReference != "touristclaim-1" || got.Amount != "240.00" ||
		got.PayoutMode != "card" || got.PayingAccount != "refunds" {
		t.Fatalf("payload = %+v", got)
	}
}

func TestTouristPayoutReady(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	row := storedTouristClaim{Reference: "touristclaim-1", State: TouristClaimStatePayoutQueued,
		Currency: pack.Currency, FractionalDigits: pack.FractionalDigits,
		PayoutMode: countrypack.TouristRefundPayoutBankTransfer}
	payout := storedTouristPayout{Claim: row.Reference, Mode: row.PayoutMode,
		AmountMinor: 24000, PayoutAccountReference: "payout-1"}
	if !touristPayoutReady(pack, row, payout) {
		t.Fatal("ready bank transfer refused")
	}
	for _, tc := range []struct {
		name   string
		change func(*storedTouristClaim, *storedTouristPayout)
	}{
		{"nil pack", func(*storedTouristClaim, *storedTouristPayout) {}},
		{"blank claim", func(c *storedTouristClaim, _ *storedTouristPayout) { c.Reference = "" }},
		{"wrong state", func(c *storedTouristClaim, _ *storedTouristPayout) { c.State = TouristClaimStatePaid }},
		{"wrong currency", func(c *storedTouristClaim, _ *storedTouristPayout) { c.Currency = "other" }},
		{"wrong digits", func(c *storedTouristClaim, _ *storedTouristPayout) { c.FractionalDigits++ }},
		{"wrong payout claim", func(_ *storedTouristClaim, p *storedTouristPayout) { p.Claim = "other" }},
		{"zero amount", func(_ *storedTouristClaim, p *storedTouristPayout) { p.AmountMinor = 0 }},
		{"card mode", func(c *storedTouristClaim, p *storedTouristPayout) {
			c.PayoutMode, p.Mode = countrypack.TouristRefundPayoutCard, countrypack.TouristRefundPayoutCard
		}},
		{"missing account", func(_ *storedTouristClaim, p *storedTouristPayout) { p.PayoutAccountReference = "" }},
		{"mode mismatch", func(c *storedTouristClaim, _ *storedTouristPayout) {
			c.PayoutMode = countrypack.TouristRefundPayoutOperator
		}},
	} {
		c, p := row, payout
		tc.change(&c, &p)
		gotPack := pack
		if tc.name == "nil pack" {
			gotPack = nil
		}
		if touristPayoutReady(gotPack, c, p) {
			t.Errorf("%s accepted", tc.name)
		}
	}
}

func TestTouristPayoutHandlerGuards(t *testing.T) {
	t.Parallel()
	h := NewTouristPayoutHandler(nil, nil, nil)
	for _, tc := range []payoutHTTPProblemCase{
		{method: "POST", path: TouristClaimPayoutPath, status: 503},
		{method: "GET", path: TouristClaimPayoutPath, status: 405},
	} {
		assertPayoutHTTPProblem(t, h, authPrincipalForPayoutTest(), tc)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, TouristClaimPayoutPath, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous payout = %d", rec.Code)
	}
}

func TestTouristPayoutRolesFallback(t *testing.T) {
	t.Parallel()
	if roles := touristPayoutRoles(nil); len(roles) != 1 || roles[0] != RolePaymentsOfficer {
		t.Fatalf("nil pack roles = %v", roles)
	}
	pack := refundReadPack(t)
	if roles := touristPayoutRoles(pack); len(roles) == 0 || roles[0] != RolePaymentsOfficer {
		t.Fatalf("pack roles = %v", roles)
	}
}

func authPrincipalForPayoutTest() auth.Principal {
	return auth.Principal{ID: "payout-officer", Roles: []auth.Role{auth.Role(RolePaymentsOfficer)}}
}
