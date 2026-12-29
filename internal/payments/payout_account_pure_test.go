package payments

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	payoutTestIdentifier = "PAYOUT000001"
	payoutTestHolder     = "Ada Lovelace"
)

func TestNormalizePayoutIdentifier(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := normalizePayoutIdentifier(" payout-000001 ", pack); !ok || got != payoutTestIdentifier {
		t.Fatalf("normalize identifier = %q, %t", got, ok)
	}
	if _, ok := normalizePayoutIdentifier("bad!", pack); ok {
		t.Fatal("invalid identifier accepted")
	}
	if _, ok := normalizePayoutIdentifier("", pack); ok {
		t.Fatal("blank identifier accepted")
	}
	if _, ok := normalizePayoutIdentifier(payoutTestIdentifier, nil); ok {
		t.Fatal("nil pack accepted identifier")
	}
}

func TestNormalizeHolderName(t *testing.T) {
	t.Parallel()
	if got, ok := normalizeHolderName("  Ada   Lovelace "); !ok || got != payoutTestHolder {
		t.Fatalf("normalize holder = %q, %t", got, ok)
	}
	for _, bad := range []string{"", "   ", "Ada\nLovelace"} {
		if _, ok := normalizeHolderName(bad); ok {
			t.Fatalf("bad holder %q accepted", bad)
		}
	}
}

func TestHolderNameMatches(t *testing.T) {
	t.Parallel()
	if !holderNameMatches("ada lovelace", []string{payoutTestHolder}) {
		t.Fatal("holder case-insensitive match failed")
	}
	if holderNameMatches("Other Person", []string{payoutTestHolder}) {
		t.Fatal("third party holder matched")
	}
	if holderNameMatches(payoutTestHolder, nil) {
		t.Fatal("empty holder names matched")
	}
}

func TestPayoutIdentifierMaskAndReference(t *testing.T) {
	t.Parallel()
	if got := payoutIdentifierLastFour(payoutTestIdentifier); got != "0001" {
		t.Fatalf("last four = %q", got)
	}
	if got := payoutIdentifierLastFour("ABC"); got != "ABC" {
		t.Fatalf("short last four = %q", got)
	}
	if got := maskPayoutIdentifier("0001", 12); got != "********0001" {
		t.Fatalf("masked = %q", got)
	}
	if got := maskPayoutIdentifier("ABC", 3); got != "***" {
		t.Fatalf("short masked = %q", got)
	}
	if ref := newPayoutAccountReference(); len(ref) <= len("payout-") {
		t.Fatalf("reference = %q", ref)
	}
}

func TestActivePayoutMandate(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack := &countrypack.Pack{Timezone: "UTC"}
	if activePayoutMandate(nil, pack, now) {
		t.Fatal("empty mandates active")
	}
	cases := []struct {
		name    string
		mandate AccountMandate
		want    bool
	}{
		{"active", AccountMandate{State: "accepted", ValidFrom: "2026-01-01", ValidUntil: "2027-01-01"}, true},
		{"open end", AccountMandate{State: "accepted", ValidFrom: "2026-01-01"}, true},
		{"future", AccountMandate{State: "accepted", ValidFrom: "2026-12-16", ValidUntil: "2027-01-01"}, false},
		{"expired", AccountMandate{State: "accepted", ValidFrom: "2026-01-01", ValidUntil: "2026-12-15"}, false},
		{"offered", AccountMandate{State: "offered", ValidFrom: "2026-01-01"}, false},
		{"blank from", AccountMandate{State: "accepted"}, false},
	}
	for _, tc := range cases {
		if got := activePayoutMandate([]AccountMandate{tc.mandate}, pack, now); got != tc.want {
			t.Errorf("%s active = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestPayoutAccountValidationErrorAndChannel(t *testing.T) {
	t.Parallel()
	if err := newPayoutValidationError(); err != nil {
		t.Fatalf("empty validation error = %v", err)
	}
	err := newPayoutValidationError(api.FieldError{Pointer: "/x", Reason: "missing"})
	if err == nil || err.Error() != "validation failed" {
		t.Fatalf("validation error = %v", err)
	}
	cases := []struct {
		name  string
		actor auth.Principal
		want  string
	}{
		{"applicant", auth.Principal{ID: "principal-a", Roles: []auth.Role{auth.RoleApplicant}}, "self_service"},
		{"staff", auth.Principal{ID: "principal-a", Roles: []auth.Role{auth.RoleMaker}}, "staff"},
		{"anonymous", auth.Principal{}, "none"},
	}
	for _, tc := range cases {
		if got := channelForPaymentActor(tc.actor); got != tc.want {
			t.Errorf("%s channel = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestPayoutAccountHandlerMethodPrincipalAndDecodeFailures(t *testing.T) {
	t.Parallel()
	h := NewPayoutAccountHandler(nil)
	cases := []struct {
		name   string
		method string
		path   string
		body   string
		actor  bool
		want   int
	}{
		{"collection method", http.MethodGet, PayoutAccountsPath, "", false, http.StatusMethodNotAllowed},
		{"item method", http.MethodPost, "/api/v1/payout-accounts/payout-1", "", false, http.StatusMethodNotAllowed},
		{"list method", http.MethodPost, "/api/v1/taxpayers/taxpayer-1/payout-accounts", "", false, http.StatusMethodNotAllowed},
		{"missing principal", http.MethodPost, PayoutAccountsPath, "{}", false, http.StatusUnauthorized},
		{"bad json", http.MethodPost, PayoutAccountsPath, "{", true, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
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
