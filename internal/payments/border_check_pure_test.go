package payments

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	borderTestCode     = "CHECKCODE"
	borderTestPurchase = "2026-11-25"
	borderTestDepart   = "2026-12-15"
	borderTestRule     = "non_resident"
	borderDisallowed   = "resident"
	borderGuardOfficer = "officer"
	allowHeader        = "Allow"
)

func borderOfficer(id string) auth.Principal {
	return auth.Principal{ID: domain.PrincipalID(id), Roles: []auth.Role{RoleCustomsOfficer}}
}

func borderTestPack(windowDays int) *countrypack.Pack {
	return &countrypack.Pack{Permissions: map[string][]string{
		PermissionValidateExit: {RoleCustomsOfficer},
	}, Payments: countrypack.PaymentsPolicy{
		TouristRefunds: countrypack.TouristRefundsPolicy{
			ExitWindowDays:     windowDays,
			InspectionValue:    "5000.00",
			ResidencyRuleKinds: []string{borderTestRule, "foreign_national"},
		},
	}}
}

func TestBorderValidationError(t *testing.T) {
	t.Parallel()
	if err := newBorderValidationError(); err != nil {
		t.Fatalf("empty validation error = %v", err)
	}
	err := newBorderValidationError(api.FieldError{Pointer: "/x", Reason: "missing"})
	if err == nil || err.Error() != "border validation failed" {
		t.Fatalf("validation error = %v", err)
	}
}

func TestNormalizeExitCheckRequest(t *testing.T) {
	t.Parallel()
	req, issues := normalizeExitCheckRequest(TouristExitCheckRequest{
		VerificationCode: " " + borderTestCode + " ", ResidencyRule: " " + borderTestRule + " ",
	})
	if len(issues) != 0 || req.VerificationCode != borderTestCode || req.ResidencyRule != borderTestRule {
		t.Fatalf("normalized = %+v, %v", req, issues)
	}
	cases := []struct {
		name  string
		req   TouristExitCheckRequest
		count int
	}{
		{"blank code", TouristExitCheckRequest{VerificationCode: " ", ResidencyRule: borderTestRule}, 1},
		{"blank rule", TouristExitCheckRequest{VerificationCode: borderTestCode}, 1},
		{"both blank", TouristExitCheckRequest{}, 2},
	}
	for _, tc := range cases {
		_, got := normalizeExitCheckRequest(tc.req)
		if len(got) != tc.count {
			t.Errorf("%s issues = %+v, want %d", tc.name, got, tc.count)
		}
	}
	_, got := normalizeExitCheckRequest(TouristExitCheckRequest{})
	if got[0].Pointer != verificationCodePointer || got[0].Reason != reasonVerificationCodeError ||
		got[1].Pointer != residencyRulePointer || got[1].Reason != fieldReasonMissing {
		t.Fatalf("blank request issues = %+v", got)
	}
}

func TestNormalizeInspectionRequest(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", maxInspectionReasonRunes)
	if input, issues := normalizeInspectionRequest(TouristInspectionRequest{
		Decision: InspectionDecisionRejected, Reason: " " + long + " ",
	}); len(issues) != 0 || input.Reason != long {
		t.Fatalf("boundary reason = %+v, %v", input, issues)
	}
	cases := []struct {
		name    string
		req     TouristInspectionRequest
		pointer string
		reason  string
	}{
		{"passed", TouristInspectionRequest{Decision: InspectionDecisionPassed}, "", ""},
		{"passed with reason", TouristInspectionRequest{Decision: InspectionDecisionPassed, Reason: "extra"}, inspectionReasonPointer, fieldReasonInvalid},
		{"rejected without reason", TouristInspectionRequest{Decision: InspectionDecisionRejected}, inspectionReasonPointer, fieldReasonMissing},
		{"rejected control", TouristInspectionRequest{Decision: InspectionDecisionRejected, Reason: "a\nb"}, inspectionReasonPointer, fieldReasonInvalid},
		{"rejected too long", TouristInspectionRequest{Decision: InspectionDecisionRejected, Reason: long + "b"}, inspectionReasonPointer, fieldReasonInvalid},
		{"unknown decision", TouristInspectionRequest{Decision: "maybe"}, inspectionDecisionPointer, fieldReasonInvalid},
		{"blank decision", TouristInspectionRequest{}, inspectionDecisionPointer, fieldReasonInvalid},
	}
	for _, tc := range cases {
		_, issues := normalizeInspectionRequest(tc.req)
		if tc.pointer == "" {
			if len(issues) != 0 {
				t.Errorf("%s issues = %+v", tc.name, issues)
			}
			continue
		}
		if len(issues) != 1 || issues[0].Pointer != tc.pointer || issues[0].Reason != tc.reason {
			t.Errorf("%s issues = %+v, want %s %s", tc.name, issues, tc.pointer, tc.reason)
		}
	}
}

func TestResidencyRuleAllowed(t *testing.T) {
	t.Parallel()
	if !residencyRuleAllowed(" "+borderTestRule+" ", []string{borderTestRule}) {
		t.Fatal("configured rule refused")
	}
	if residencyRuleAllowed(borderDisallowed, []string{borderTestRule}) {
		t.Fatal("unconfigured rule accepted")
	}
	if residencyRuleAllowed(borderTestRule, nil) {
		t.Fatal("rule accepted without configured kinds")
	}
}

func TestExitWithinWindow(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name             string
		purchase, depart string
		window           int
		want             bool
	}{
		{"same day", borderTestDepart, borderTestDepart, 90, true},
		{"day 20", borderTestPurchase, borderTestDepart, 90, true},
		{"day 90", "2026-09-16", borderTestDepart, 90, true},
		{"day 91", "2026-09-15", borderTestDepart, 90, false},
		{"future purchase", "2026-12-16", borderTestDepart, 90, false},
		{"bad purchase", "not-a-day", borderTestDepart, 90, false},
		{"bad departure", borderTestPurchase, "2026-13-01", 90, false},
	}
	for _, tc := range cases {
		if got := exitWithinWindow(tc.purchase, tc.depart, tc.window); got != tc.want {
			t.Errorf("%s = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func exitFacts(total int64) exitCheckFacts {
	return exitCheckFacts{
		TotalSpendMinor: total, InspectionValueMinor: 500000,
		EarliestInvoiceDay: borderTestPurchase, DepartureDay: borderTestDepart,
		WindowDays: 90, ResidencyRule: borderTestRule,
		ResidencyRuleKinds: []string{borderTestRule},
	}
}

func TestDecideExitCheck(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		adjust func(*exitCheckFacts)
		state  string
		reason string
	}{
		{"under inspection value", func(*exitCheckFacts) {}, TouristClaimStateExitValidated, ""},
		{"exactly inspection value", func(f *exitCheckFacts) { f.TotalSpendMinor = 500000 }, TouristClaimStateInspectionRequired, ""},
		{"above inspection value", func(f *exitCheckFacts) { f.TotalSpendMinor = 800000 }, TouristClaimStateInspectionRequired, ""},
		{"outside window", func(f *exitCheckFacts) { f.EarliestInvoiceDay = "2026-09-11" }, TouristClaimStateRejectedBorder, string(domain.ReasonDepartureOutsideWindow)},
		{"residency fails", func(f *exitCheckFacts) { f.ResidencyRule = borderDisallowed }, TouristClaimStateRejectedBorder, string(domain.ReasonResidencyRuleFailed)},
	}
	for _, tc := range cases {
		facts := exitFacts(24000)
		tc.adjust(&facts)
		got := decideExitCheck(facts)
		if got.State != tc.state || got.Reason != tc.reason {
			t.Errorf("%s = %+v, want %s %q", tc.name, got, tc.state, tc.reason)
		}
	}
}

func TestExitDecisionRefusal(t *testing.T) {
	t.Parallel()
	if err := (exitDecision{State: TouristClaimStateExitValidated}).refusal(); err != nil {
		t.Fatalf("validated decision refusal = %v", err)
	}
	cases := []struct {
		decision exitDecision
		reason   domain.Code
		pointer  string
	}{
		{decideExitCheck(exitFactsWith(func(f *exitCheckFacts) { f.EarliestInvoiceDay = "2026-09-11" })),
			domain.ReasonDepartureOutsideWindow, departurePointer},
		{decideExitCheck(exitFactsWith(func(f *exitCheckFacts) { f.ResidencyRule = borderDisallowed })),
			domain.ReasonResidencyRuleFailed, residencyRulePointer},
	}
	for _, tc := range cases {
		err := tc.decision.refusal()
		fields, ok := api.ConflictFields(err)
		if !ok || fields[0].Reason != string(tc.reason) || fields[0].Pointer != tc.pointer {
			t.Fatalf("refusal = %v, %+v; want %s at %s", err, fields, tc.reason, tc.pointer)
		}
	}
}

func exitFactsWith(adjust func(*exitCheckFacts)) exitCheckFacts {
	facts := exitFacts(24000)
	adjust(&facts)
	return facts
}

func TestTouristClaimCanMove(t *testing.T) {
	t.Parallel()
	allowed := []struct{ from, to string }{
		{TouristClaimStateIssued, TouristClaimStateAtBorder},
		{TouristClaimStateIssued, TouristClaimStateExpired},
		{TouristClaimStateAtBorder, TouristClaimStateExitValidated},
		{TouristClaimStateAtBorder, TouristClaimStateInspectionRequired},
		{TouristClaimStateAtBorder, TouristClaimStateRejectedBorder},
		{TouristClaimStateAtBorder, TouristClaimStateExpired},
		{TouristClaimStateInspectionRequired, TouristClaimStateExitValidated},
		{TouristClaimStateInspectionRequired, TouristClaimStateRejectedBorder},
		{TouristClaimStateInspectionRequired, TouristClaimStateExpired},
		{TouristClaimStateExitValidated, TouristClaimStatePayoutQueued},
		{TouristClaimStateExitValidated, TouristClaimStatePaid},
		{TouristClaimStatePayoutQueued, TouristClaimStatePaid},
	}
	for _, tc := range allowed {
		if !touristClaimCanMove(tc.from, tc.to) {
			t.Errorf("move %s -> %s refused", tc.from, tc.to)
		}
	}
	refused := []struct{ from, to string }{
		{TouristClaimStateIssued, TouristClaimStateExitValidated},
		{TouristClaimStateInspectionRequired, TouristClaimStateAtBorder},
		{TouristClaimStateExitValidated, TouristClaimStateExpired},
		{TouristClaimStateRejectedBorder, TouristClaimStateExpired},
		{TouristClaimStateExpired, TouristClaimStateIssued},
		{TouristClaimStateAtBorder, TouristClaimStateAtBorder},
		{TouristClaimStatePaid, TouristClaimStatePayoutQueued},
	}
	for _, tc := range refused {
		if touristClaimCanMove(tc.from, tc.to) {
			t.Errorf("move %s -> %s allowed", tc.from, tc.to)
		}
	}
}

func TestExitWindowCutoff(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if got := exitWindowCutoff(borderTestPack(90), now); got != "2026-09-16" {
		t.Fatalf("cutoff = %q, want 2026-09-16", got)
	}
	if got := exitWindowCutoff(nil, now); got != "2026-12-15" {
		t.Fatalf("nil pack cutoff = %q", got)
	}
}

func TestInspectionOutcome(t *testing.T) {
	t.Parallel()
	state, reason := inspectionOutcome(inspectionInput{Decision: InspectionDecisionPassed})
	if state != TouristClaimStateExitValidated || reason != "" {
		t.Fatalf("passed outcome = %s %q", state, reason)
	}
	state, reason = inspectionOutcome(inspectionInput{Decision: InspectionDecisionRejected, Reason: "goods missing"})
	if state != TouristClaimStateRejectedBorder || reason != "goods missing" {
		t.Fatalf("rejected outcome = %s %q", state, reason)
	}
}

func TestBorderCheckRolesAndAccess(t *testing.T) {
	t.Parallel()
	if roles := validateExitRoles(nil); len(roles) != 1 || roles[0] != RoleCustomsOfficer {
		t.Fatalf("default roles = %v", roles)
	}
	pack := &countrypack.Pack{Permissions: map[string][]string{PermissionValidateExit: {"customs_officer"}}}
	roles := validateExitRoles(pack)
	if len(roles) != 1 || roles[0] != RoleCustomsOfficer {
		t.Fatalf("pack roles = %v", roles)
	}
	mutated := roles
	mutated[0] = "changed"
	if roles[0] != "changed" || validateExitRoles(pack)[0] != RoleCustomsOfficer {
		t.Fatal("validateExitRoles did not return a fresh slice")
	}
	access := borderCheckAccess(pack)
	if access.Description != borderCheckAccessDescription || !access.RequiresPrincipal ||
		access.Ownership != accessNone || access.Office != accessNone {
		t.Fatalf("access = %+v", access)
	}
	if !hasAnyRole(borderOfficer(borderGuardOfficer), access.Roles) || hasAnyRole(claimOperator("operator"), access.Roles) {
		t.Fatal("role matching is wrong")
	}
}

func TestBorderCheckHandlerGuards(t *testing.T) {
	t.Parallel()
	h := NewBorderCheckHandler(nil, nil, nil)
	rec := payoutHTTP(t, h, borderOfficer(borderGuardOfficer), http.MethodGet, TouristClaimExitChecksPath, "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get(allowHeader) != http.MethodPost {
		t.Fatalf("get exit check = %d %q", rec.Code, rec.Header().Get(allowHeader))
	}
	rec = payoutHTTP(t, h, borderOfficer(borderGuardOfficer), http.MethodPost, TouristClaimExitChecksPath, "{}")
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("post exit check without dependencies = %d", rec.Code)
	}
	rec = payoutHTTP(t, h, borderOfficer(borderGuardOfficer), http.MethodGet, TouristClaimInspectionPath, "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get(allowHeader) != http.MethodPost {
		t.Fatalf("get inspection = %d %q", rec.Code, rec.Header().Get(allowHeader))
	}
	rec = payoutHTTP(t, h, borderOfficer(borderGuardOfficer), http.MethodPost, TouristClaimInspectionPath, "{}")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("post inspection without dependencies = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, TouristClaimExitChecksPath, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous exit check = %d", rec.Code)
	}
}

func TestTouristExpiryUnavailable(t *testing.T) {
	t.Parallel()
	if (TouristExpiry{}).Name() != JobTouristExpiry {
		t.Fatal("tourist expiry name is wrong")
	}
	st := &Store{}
	for _, job := range []TouristExpiry{
		{}, {Store: st}, {Store: st, Pack: borderTestPack(90)}, {Pack: borderTestPack(90)},
	} {
		if err := job.RunDaily(t.Context(), ""); !errors.Is(err, domain.ErrUnavailable) {
			t.Fatalf("unavailable expiry job error = %v", err)
		}
	}
}
