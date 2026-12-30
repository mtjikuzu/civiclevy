package payments

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	fundingTestClaimOne    = "RFC-1"
	fundingTestClaimTwo    = "RFC-2"
	fundingTestReference   = "FND-1"
	fundingTestCurrency    = "example"
	fundingTestInvalidCode = "invalid_amount"
	fundingTestTotalField  = "/total"
	fundingTestActorID     = "actor"
)

func TestParseRefundFundingRequestAcceptsClaimsAndOptionalTotal(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	for _, tc := range []struct {
		name      string
		req       RefundFundingRequest
		claims    []string
		specified bool
		minor     int64
	}{
		{"with total", RefundFundingRequest{Claims: []string{" " + fundingTestClaimOne + " ", fundingTestClaimTwo}, Total: "350.00"},
			[]string{fundingTestClaimOne, fundingTestClaimTwo}, true, 35000},
		{"without total", RefundFundingRequest{Claims: []string{fundingTestClaimOne}},
			[]string{fundingTestClaimOne}, false, 0},
	} {
		input, err := parseRefundFundingRequest(pack, tc.req)
		if err != nil || !slices.Equal(input.claims, tc.claims) ||
			input.totalSpecified != tc.specified || input.totalMinor != tc.minor {
			t.Errorf("%s: input = %+v, err %v", tc.name, input, err)
		}
	}
}

func TestParseRefundFundingRequestReportsFieldIssues(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	for _, tc := range []struct {
		name            string
		req             RefundFundingRequest
		pointer, reason string
	}{
		{"no claims", RefundFundingRequest{Total: "1.00"}, "/claims", "claims_required"},
		{"blank claim", RefundFundingRequest{Claims: []string{" "}}, "/claims/0", "claim_required"},
		{"duplicate claim", RefundFundingRequest{Claims: []string{fundingTestClaimOne, " " + fundingTestClaimOne}},
			"/claims/1", "claim_duplicated"},
		{"malformed total", RefundFundingRequest{Claims: []string{fundingTestClaimOne}, Total: "nope"},
			fundingTestTotalField, fundingTestInvalidCode},
		{"zero total", RefundFundingRequest{Claims: []string{fundingTestClaimOne}, Total: "0.00"},
			fundingTestTotalField, fundingTestInvalidCode},
		{"negative total", RefundFundingRequest{Claims: []string{fundingTestClaimOne}, Total: "-5.00"},
			fundingTestTotalField, fundingTestInvalidCode},
	} {
		_, err := parseRefundFundingRequest(pack, tc.req)
		assertRefundFundingIssue(t, err, tc.pointer, tc.reason)
	}
}

func TestParseRefundFundingRequestCollectsEveryIssue(t *testing.T) {
	t.Parallel()
	_, err := parseRefundFundingRequest(refundReadPack(t),
		RefundFundingRequest{Claims: []string{"", ""}, Total: "bad"})
	var validation *fieldValidationError
	if !errors.As(err, &validation) || len(validation.Issues) != 3 {
		t.Fatalf("issues = %v, want three issues", err)
	}
}

func assertRefundFundingIssue(t *testing.T, err error, pointer, reason string) {
	t.Helper()
	var validation *fieldValidationError
	if !errors.As(err, &validation) || len(validation.Issues) == 0 ||
		validation.Issues[0].Pointer != pointer || validation.Issues[0].Reason != reason {
		t.Fatalf("validation = %v; want %s %s", err, pointer, reason)
	}
}

func fundingClaimForTest(reference, state string, digits int, minor *int64) RefundClaim {
	return RefundClaim{
		Reference: reference, State: state, Currency: fundingTestCurrency,
		fractionalDigits: digits, residualMinor: minor,
	}
}

func TestRefundFundingClaimReadinessAndTotal(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	value := int64(100)
	zero := int64(0)
	for _, tc := range []struct {
		name  string
		claim RefundClaim
		ready bool
	}{
		{"ready", fundingClaimForTest(fundingTestClaimOne, RefundClaimStateAwaitingFunding, 2, &value), true},
		{"missing reference", fundingClaimForTest("", RefundClaimStateAwaitingFunding, 2, &value), false},
		{"wrong state", fundingClaimForTest(fundingTestClaimOne, refundApproved, 2, &value), false},
		{"no residual", fundingClaimForTest(fundingTestClaimOne, RefundClaimStateAwaitingFunding, 2, nil), false},
	} {
		if got := refundFundingClaimReady(tc.claim); got != tc.ready {
			t.Errorf("%s: ready = %t, want %t", tc.name, got, tc.ready)
		}
	}
	ready := []RefundClaim{
		fundingClaimForTest(fundingTestClaimOne, RefundClaimStateAwaitingFunding, 2, &value),
		fundingClaimForTest(fundingTestClaimTwo, RefundClaimStateAwaitingFunding, 2, &value),
	}
	if total, err := refundFundingTotal(pack, ready); err != nil || total != 200 {
		t.Fatalf("total = %d, %v; want 200", total, err)
	}
	for _, tc := range []struct {
		name  string
		pack  *countrypack.Pack
		claim RefundClaim
	}{
		{"no pack", nil, ready[0]},
		{"wrong currency", pack, RefundClaim{Reference: fundingTestClaimOne, State: RefundClaimStateAwaitingFunding,
			Currency: "other", fractionalDigits: 2, residualMinor: &value}},
		{"wrong scale", pack, fundingClaimForTest(fundingTestClaimOne, RefundClaimStateAwaitingFunding, 0, &value)},
		{"zero residual", pack, fundingClaimForTest(fundingTestClaimOne, RefundClaimStateAwaitingFunding, 2, &zero)},
		{"missing residual", pack, fundingClaimForTest(fundingTestClaimOne, RefundClaimStateAwaitingFunding, 2, nil)},
	} {
		if _, err := refundFundingTotal(tc.pack, []RefundClaim{tc.claim}); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("%s: err = %v, want unavailable", tc.name, err)
		}
	}
}

func TestRefundFundingStoredViewRendersRecordedRow(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	at := time.Date(2026, 12, 15, 12, 0, 0, 123456789, time.UTC)
	row := storedRefundFunding{
		Reference: fundingTestReference, TotalMinor: 35000, Currency: pack.Currency,
		FractionalDigits: pack.FractionalDigits, RecordedBy: "treasury-1", RecordedAt: at,
		Claims: []string{fundingTestClaimOne, fundingTestClaimTwo},
	}
	view, err := refundFundingStoredView(row)
	if err != nil || view.Reference != fundingTestReference || view.Total != "350.00" ||
		view.Currency != pack.Currency || view.RecordedBy != "treasury-1" ||
		!slices.Equal(view.Claims, []string{fundingTestClaimOne, fundingTestClaimTwo}) ||
		!view.RecordedAt.Equal(at.Truncate(time.Microsecond)) ||
		view.RecordedAt.Location() != time.UTC {
		t.Fatalf("view = %+v, err %v", view, err)
	}
	for _, tc := range []struct {
		name string
		row  storedRefundFunding
	}{
		{"blank currency", storedRefundFunding{Reference: fundingTestReference, Claims: []string{fundingTestClaimOne}}},
		{"negative scale", storedRefundFunding{Reference: fundingTestReference, Currency: fundingTestCurrency,
			FractionalDigits: -1, Claims: []string{fundingTestClaimOne}}},
		{"no claims", storedRefundFunding{Reference: fundingTestReference, Currency: fundingTestCurrency,
			FractionalDigits: 2}},
		{"blank reference", storedRefundFunding{Currency: fundingTestCurrency, FractionalDigits: 2,
			Claims: []string{fundingTestClaimOne}}},
	} {
		if _, err := refundFundingStoredView(tc.row); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("%s: err = %v, want unavailable", tc.name, err)
		}
	}
}
