package payments

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	refundOpTestLicence    = "OP-123456"
	refundOpTestPrincipal  = "principal-operator-1"
	refundOpTestBond       = "1000.00"
	refundOpTestValidDay   = "2027-01-01"
	refundOpTestCommission = "0.10"
)

func refundOpTestPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	return pack
}

func refundOpTestRequest() CreateRefundOperatorRequest {
	return CreateRefundOperatorRequest{
		Principal:         refundOpTestPrincipal,
		LicenceNumber:     refundOpTestLicence,
		LicenceValidUntil: refundOpTestValidDay,
		BondAmount:        refundOpTestBond,
		BondExpiresOn:     refundOpTestValidDay,
		Commission:        refundOpTestCommission,
	}
}

func TestRefundOperatorFieldsValid(t *testing.T) {
	t.Parallel()
	pack := refundOpTestPack(t)
	req := refundOpTestRequest()
	req.Principal = "  Example   Operator  "
	req.LicenceNumber = " OP-123456 "
	req.BondAmount = "1250.5"
	req.Commission = " 0.10 "
	value, issues, err := refundOperatorFields(pack, req)
	if err != nil || len(issues) != 0 {
		t.Fatalf("fields = %+v issues=%+v err=%v", value, issues, err)
	}
	if value.Principal != "Example Operator" || value.LicenceNumber != "OP-123456" ||
		value.BondAmountMinor != 125050 || value.Commission != "0.10" ||
		value.LicenceValidUntil.Format(time.DateOnly) != refundOpTestValidDay ||
		value.BondExpiresOn.Format(time.DateOnly) != refundOpTestValidDay {
		t.Fatalf("value = %+v", value)
	}
}

func TestRefundOperatorFieldIssues(t *testing.T) {
	t.Parallel()
	pack := refundOpTestPack(t)
	cases := []struct {
		name    string
		mutate  func(*CreateRefundOperatorRequest)
		pointer string
		reason  string
	}{
		{"missing principal", func(r *CreateRefundOperatorRequest) { r.Principal = " " }, "/principal", reasonRefundOperatorPrincipalRequired},
		{"control principal", func(r *CreateRefundOperatorRequest) { r.Principal = "bad\nname" }, "/principal", reasonRefundOperatorPrincipalRequired},
		{"long principal", func(r *CreateRefundOperatorRequest) { r.Principal = strings.Repeat("a", 161) }, "/principal", reasonRefundOperatorPrincipalRequired},
		{"missing licence", func(r *CreateRefundOperatorRequest) { r.LicenceNumber = "" }, "/licence_number", reasonRefundOperatorLicenceRequired},
		{"long licence", func(r *CreateRefundOperatorRequest) { r.LicenceNumber = strings.Repeat("a", 121) }, "/licence_number", reasonRefundOperatorLicenceRequired},
		{"bad licence date", func(r *CreateRefundOperatorRequest) { r.LicenceValidUntil = "2027-02-30" }, "/licence_valid_until", reasonRefundOperatorDateInvalid},
		{"bad bond date", func(r *CreateRefundOperatorRequest) { r.BondExpiresOn = "01/01/2027" }, "/bond_expires_on", reasonRefundOperatorDateInvalid},
		{"zero bond", func(r *CreateRefundOperatorRequest) { r.BondAmount = "0.00" }, "/bond_amount", reasonRefundOperatorBondAmountInvalid},
		{"scale bond", func(r *CreateRefundOperatorRequest) { r.BondAmount = "10.001" }, "/bond_amount", reasonRefundOperatorBondAmountInvalid},
		{"bad commission", func(r *CreateRefundOperatorRequest) { r.Commission = "-0.10" }, "/commission", reasonRefundOperatorCommissionInvalid},
		{"above cap", func(r *CreateRefundOperatorRequest) { r.Commission = "0.11" }, "/commission", reasonRefundOperatorCommissionAboveCap},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := refundOpTestRequest()
			tc.mutate(&req)
			_, issues, err := refundOperatorFields(pack, req)
			if err != nil || len(issues) != 1 || issues[0].Pointer != tc.pointer ||
				issues[0].Reason != tc.reason {
				t.Fatalf("issues = %+v err=%v; want %s at %s", issues, err, tc.reason, tc.pointer)
			}
		})
	}
}

func TestRefundOperatorCommissionCapInvalidErrors(t *testing.T) {
	t.Parallel()
	pack := refundOpTestPack(t)
	pack.Payments.TouristRefunds.MaximumOperatorCommission = domain.Decimal{}
	if _, _, err := refundOperatorFields(pack, refundOpTestRequest()); err == nil {
		t.Fatal("empty cap accepted")
	}
	if above, err := refundOperatorCommissionAboveCap("bad", pack.Payments.TouristRefunds.MaximumOperatorCommission); err == nil || above {
		t.Fatalf("bad commission = %t, %v", above, err)
	}
}

func TestRefundOperatorExpiryRules(t *testing.T) {
	t.Parallel()
	pack := refundOpTestPack(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		licence   string
		bond      string
		wantCode  domain.Code
		wantValid bool
	}{
		{"today valid", "2027-01-01", "2027-01-01", "", true},
		{"licence ends today", "2026-12-15", "2027-01-01", "", true},
		{"licence ended yesterday", "2026-12-14", "2027-01-01", domain.ReasonOperatorLicenceExpired, false},
		{"bond ended yesterday", "2027-01-01", "2026-12-14", domain.ReasonOperatorBondExpired, false},
		{"licence checked first", "2026-12-14", "2026-12-14", domain.ReasonOperatorLicenceExpired, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := refundOpTestRequest()
			req.LicenceValidUntil = tc.licence
			req.BondExpiresOn = tc.bond
			_, issues, err := refundOperatorValueFor(pack, now, req)
			assertRefundOpExpiry(t, issues, err, tc.wantCode, tc.wantValid)
		})
	}
}

func assertRefundOpExpiry(t *testing.T, issues []api.FieldError, err error,
	wantCode domain.Code, wantValid bool,
) {
	t.Helper()
	if wantValid {
		if err != nil || len(issues) != 0 {
			t.Fatalf("valid value had issues=%+v err=%v", issues, err)
		}
		return
	}
	if len(issues) != 0 || conflictReason(err) != wantCode {
		t.Fatalf("issues=%+v err=%v; want %q", issues, err, wantCode)
	}
}

func TestRefundOperatorCreateReportsInvalidCap(t *testing.T) {
	t.Parallel()
	pack := refundOpTestPack(t)
	pack.Payments.TouristRefunds.MaximumOperatorCommission = domain.Decimal{}
	svc := &RefundOperatorService{
		store: new(Store), pack: pack,
		clock:  clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)),
		writer: audit.NewWriter(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))),
	}
	actor := auth.Principal{ID: "principal-officer", Roles: []auth.Role{RolePaymentsOfficer}}
	if _, err := svc.Create(t.Context(), actor, "req", refundOpTestRequest()); err == nil {
		t.Fatal("invalid cap create succeeded")
	}
}

func TestRefundOperatorValueRejectsInvalidFields(t *testing.T) {
	t.Parallel()
	pack := refundOpTestPack(t)
	req := refundOpTestRequest()
	req.Principal = " "
	_, issues, err := refundOperatorValueFor(pack, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), req)
	if err != nil || len(issues) != 1 || issues[0].Pointer != "/principal" {
		t.Fatalf("invalid value issues=%+v err=%v", issues, err)
	}
}

func TestRefundOperatorValueAndHelp(t *testing.T) {
	t.Parallel()
	pack := refundOpTestPack(t)
	value, issues, err := refundOperatorValueFor(pack, time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC),
		refundOpTestRequest())
	if err != nil || len(issues) != 0 || value.Principal != refundOpTestPrincipal {
		t.Fatalf("value = %+v issues=%+v err=%v", value, issues, err)
	}
	if ref := newRefundOperatorReference(); !strings.HasPrefix(ref, refundOperatorReferenceTag) ||
		len(ref) <= len(refundOperatorReferenceTag) {
		t.Fatalf("reference = %q", ref)
	}
	view := refundOperatorBaseView(pack, storedRefundOperator{
		Reference: "operator-1", Principal: refundOpTestPrincipal,
		LicenceNumber: refundOpTestLicence, LicenceValidUntil: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		BondAmountMinor: 100000, BondExpiresOn: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		Commission: "0.10", Revision: 2,
	})
	if view.BondAmount != refundOpTestBond || view.CommissionCap != "0.10" ||
		view.PackExitWindowDays != 90 || view.ExitStampToPayoutDays != nil ||
		view.WithinPackWindow != nil {
		t.Fatalf("view = %+v", view)
	}
	applied := applyRefundOperatorTiming(view, 91)
	if applied.ExitStampToPayoutDays == nil || *applied.ExitStampToPayoutDays != 91 ||
		applied.WithinPackWindow == nil || *applied.WithinPackWindow {
		t.Fatalf("applied = %+v", applied)
	}
	if got := formatBondAmount(&countrypack.Pack{}, 100); got != "" {
		t.Fatalf("invalid pack bond = %q, want empty", got)
	}
}

type refundOpTimingStub struct {
	days     int
	observed bool
	err      error
}

func (s refundOpTimingStub) ExitStampToPayoutDays(context.Context, string) (int, bool, error) {
	return s.days, s.observed, s.err
}

func TestRefundOperatorOperatorViewTiming(t *testing.T) {
	t.Parallel()
	pack := refundOpTestPack(t)
	row := storedRefundOperator{
		Reference: "operator-1", Principal: refundOpTestPrincipal,
		LicenceNumber: refundOpTestLicence, LicenceValidUntil: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		BondAmountMinor: 100000, BondExpiresOn: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		Commission: "0.10", Revision: 1,
	}
	cases := []struct {
		name     string
		source   RefundOperatorTimingSource
		wantDays *int
		wantErr  bool
	}{
		{"none", nil, nil, false},
		{"unobserved", refundOpTimingStub{}, nil, false},
		{"observed", refundOpTimingStub{days: 12, observed: true}, intPtr(12), false},
		{"error", refundOpTimingStub{err: errors.New("timing failed")}, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc := &RefundOperatorService{pack: pack, timing: tc.source}
			view, err := svc.operatorView(t.Context(), row)
			assertRefundOpTimingView(t, view, err, tc.wantDays, tc.wantErr)
		})
	}
}

func intPtr(value int) *int { return &value }

func assertRefundOpTimingView(t *testing.T, view RefundOperator, err error,
	wantDays *int, wantErr bool,
) {
	t.Helper()
	if wantErr {
		if err == nil {
			t.Fatal("timing error was ignored")
		}
		return
	}
	if err != nil {
		t.Fatalf("view error = %v", err)
	}
	if wantDays == nil {
		if view.ExitStampToPayoutDays != nil || view.WithinPackWindow != nil {
			t.Fatalf("unexpected timing = %+v", view)
		}
		return
	}
	if view.ExitStampToPayoutDays == nil || *view.ExitStampToPayoutDays != *wantDays ||
		view.WithinPackWindow == nil || !*view.WithinPackWindow {
		t.Fatalf("timing = %+v, want days %d", view, *wantDays)
	}
}
