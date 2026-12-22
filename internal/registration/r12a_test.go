package registration

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func acceptNewCompany(t *testing.T, s *testServer, number, name, incorporationDate string) {
	t.Helper()
	simulation := s.svc.simulations[company]
	simulation.match = func(fields map[string]string) bool {
		return fields["company_number"] == number &&
			fields["incorporation_country"] == "HOME" &&
			fields["registered_name"] == name &&
			fields["incorporation_date"] == incorporationDate
	}
	s.svc.simulations[company] = simulation
	ownership := s.svc.simulations[ownershipProvider]
	ownership.match = func(fields map[string]string) bool {
		return fields[fieldCompanyNumber] == number && fields[fieldIncorporationCountry] == "HOME" && matchesExampleOfficers(fields[fieldOwnershipDigest])
	}
	s.svc.simulations[ownershipProvider] = ownership
}

func hasRiskReason(reasons []string, want string) bool {
	for _, reason := range reasons {
		if reason == want {
			return true
		}
	}
	return false
}

func approveNewProfile(t *testing.T, s *testServer, kind string, profile map[string]any) Application {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, kind, "full", profile)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec)
}

func approveLightProfile(t *testing.T, s *testServer, kind string, profile map[string]any) Application {
	t.Helper()
	body := mustJSON(t, map[string]any{"kind": kind, "profile": profile, "pass_reason": "occasional_trade"})
	rec := s.request(t, tokenOwner, http.MethodPost, lightPath, body, "")
	assertStatus(t, rec, http.StatusOK)
	pending := decodeApp(t, rec)
	if pending.State != StateSubmitted || pending.RiskPreview == nil ||
		pending.RiskPreview.Band != countrypack.RiskOutcomeStandard || len(pending.RiskPreview.Reasons) != 0 {
		t.Fatalf("light submission preview = %+v", pending.RiskPreview)
	}
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(pending.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	return decodeApp(t, approveRec)
}

func TestR12aRefundBoundaryImmediate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		refund     string
		wantReview bool
	}{
		{name: "at inclusive threshold", refund: "50000.00", wantReview: true},
		{name: "below threshold", refund: "49999.99", wantReview: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertRefundImmediateCase(t, tc.refund, tc.wantReview)
		})
	}
}

func assertRefundImmediateCase(t *testing.T, refund string, wantReview bool) {
	t.Helper()
	s := newTestServer(t)
	profile := validOrganisation()
	profile["import_intent"] = true
	profile["export_intent"] = false
	profile["expected_refund"] = refund
	draft := createDraft(t, s, tokenOwner, "organisation", "full", profile)
	submitRec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, submitRec, http.StatusOK)
	submitted := decodeApp(t, submitRec)
	if submitted.RiskPreview == nil {
		t.Fatal("submission preview missing")
	}
	if (submitted.RiskPreview.Band == countrypack.RiskOutcomeReview) != wantReview {
		t.Fatalf("preview band = %q, want review %v", submitted.RiskPreview.Band, wantReview)
	}
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	approved := decodeApp(t, approveRec)
	if approved.State != StateCompleted || approved.Risk == nil {
		t.Fatalf("approval did not expose risk immediately: %+v", approved)
	}
	if approved.Risk.Band != countrypack.RiskOutcomeReview && approved.Risk.Band != countrypack.RiskOutcomeStandard {
		t.Fatalf("unexpected band: %+v", approved.Risk)
	}
	if approved.Risk.IsReview() != wantReview {
		t.Fatalf("final band = %q, want review %v", approved.Risk.Band, wantReview)
	}
	refundReason := hasRiskReason(approved.Risk.Reasons, countrypack.ReasonNewImporterExpectedRefund)
	if wantReview && !refundReason {
		t.Fatalf("missing refund reason: %+v", approved.Risk)
	}
	if !wantReview && refundReason {
		t.Fatalf("refund reason fired below threshold: %+v", approved.Risk)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM risk_assessment WHERE subject=$1 AND revision=1 AND band=$2`,
		approved.Party, approved.Risk.Band); got != 1 {
		t.Fatalf("persisted risk rows = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT COALESCE(to_char(first_import_intent_on, 'YYYY-MM-DD'), '') FROM party WHERE reference=$1`,
		approved.Party); got != fixedInstant.UTC().Format(time.DateOnly) {
		t.Fatalf("first import intent date = %q", got)
	}
}

func TestR12aShellAndLightFinancials(t *testing.T) {
	t.Parallel()
	t.Run("newly incorporated shell", func(t *testing.T) {
		t.Parallel()
		s := newTestServer(t)
		acceptNewCompany(t, s, "00001234", "Example Holdings Ltd", "2026-12-01")
		profile := validOrganisation()
		profile["incorporation_date"] = "2026-12-01"
		profile["annual_turnover"] = "0.00"
		profile["employee_count"] = 0
		profile["expected_refund"] = "0.00"
		profile["import_intent"] = true
		profile["export_intent"] = false
		approved := approveNewProfile(t, s, "organisation", profile)
		if approved.Risk == nil || approved.Risk.Band != countrypack.RiskOutcomeReview ||
			!hasRiskReason(approved.Risk.Reasons, countrypack.ReasonPossibleShellCompany) {
			t.Fatalf("shell risk = %+v", approved.Risk)
		}
		if got := scalarInt(t, s.store,
			`SELECT count(*) FROM risk_assessment WHERE subject=$1 AND revision=1
			 AND band='review' AND reasons @> ARRAY['possible_shell_company']::text[]`,
			approved.Party); got != 1 {
			t.Fatalf("persisted shell review rows = %d, want 1", got)
		}
	})
	t.Run("light path missing financials", func(t *testing.T) {
		t.Parallel()
		s := newTestServer(t)
		acceptNewCompany(t, s, "00001234", "Example Holdings Ltd", "2026-12-01")
		profile := validOrganisation()
		profile["incorporation_date"] = "2026-12-01"
		profile["import_intent"] = true
		profile["export_intent"] = false
		delete(profile, "annual_turnover")
		delete(profile, "employee_count")
		delete(profile, "expected_refund")
		delete(profile, "bank_reference")
		approved := approveLightProfile(t, s, "organisation", profile)
		if approved.State != StateCompleted || approved.Risk == nil {
			t.Fatalf("light approval = %+v", approved)
		}
		if approved.Risk.Band != countrypack.RiskOutcomeStandard || len(approved.Risk.Reasons) != 0 {
			t.Fatalf("light missing financials risk = %+v, want standard without reasons", approved.Risk)
		}
		if got := scalarInt(t, s.store,
			`SELECT count(*) FROM risk_assessment WHERE subject=$1 AND revision=1
			 AND band='standard' AND cardinality(reasons)=0`,
			approved.Party); got != 1 {
			t.Fatalf("persisted standard rows = %d, want 1", got)
		}
	})
}

func TestR12aFirstImportIntentPreservedAcrossConversion(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	c := useMutableClock(t, s)
	firstDay := time.Date(2026, time.March, 1, 18, 0, 0, 0, time.UTC)
	c.Set(firstDay)
	lightProfile := lightEntry()["profile"].(map[string]any)
	lightProfile["import_intent"] = true
	lightProfile["export_intent"] = false
	body := mustJSON(t, map[string]any{
		"kind": "individual", "profile": lightProfile, "pass_reason": "occasional_trade",
	})
	applyRec := s.request(t, tokenOwner, http.MethodPost, lightPath, body, "")
	assertStatus(t, applyRec, http.StatusOK)
	app := decodeApp(t, applyRec)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(app.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	light := decodeApp(t, approveRec)
	if got := scalarString(t, s.store,
		`SELECT COALESCE(to_char(first_import_intent_on, 'YYYY-MM-DD'), '') FROM party WHERE reference=$1`,
		light.Party); got != "2026-03-01" {
		t.Fatalf("light first import intent date = %q", got)
	}

	c.Set(time.Date(2026, time.June, 15, 12, 0, 0, 0, time.UTC))
	conversionProfile := validIndividual()
	conversionProfile["import_intent"] = true
	conversionProfile["export_intent"] = false
	conversionProfile["expected_refund"] = "50000.00"
	conversionRec := s.request(t, tokenOwner, http.MethodPost, conversionPath(light),
		conversionBody(t, light.Pass.Revision, conversionProfile), "")
	assertStatus(t, conversionRec, http.StatusOK)
	pending := decodeApp(t, conversionRec)
	if pending.RiskPreview == nil ||
		pending.RiskPreview.Band != countrypack.RiskOutcomeStandard ||
		hasRiskReason(pending.RiskPreview.Reasons, countrypack.ReasonNewImporterExpectedRefund) {
		t.Fatalf("conversion preview used later date instead of first import date: %+v", pending.RiskPreview)
	}
	approveConversion := s.request(t, tokenCheckerA, http.MethodPost, approvePath(pending.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approveConversion, http.StatusOK)
	converted := decodeApp(t, approveConversion)
	if converted.State != StateCompleted || converted.Risk == nil ||
		converted.Risk.Band != countrypack.RiskOutcomeStandard ||
		hasRiskReason(converted.Risk.Reasons, countrypack.ReasonNewImporterExpectedRefund) {
		t.Fatalf("conversion final risk = %+v", converted.Risk)
	}
	if got := scalarString(t, s.store,
		`SELECT COALESCE(to_char(first_import_intent_on, 'YYYY-MM-DD'), '') FROM party WHERE reference=$1`,
		converted.Party); got != "2026-03-01" {
		t.Fatalf("conversion overwrote first import intent date: %q", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM risk_assessment WHERE subject=$1`, converted.Party); got != 2 {
		t.Fatalf("risk assessment rows after conversion = %d, want 2", got)
	}
	if got := scalarString(t, s.store,
		`SELECT band FROM risk_assessment WHERE subject=$1 AND revision=2`, converted.Party); got != countrypack.RiskOutcomeStandard {
		t.Fatalf("conversion revision 2 band = %q", got)
	}
}

func TestR12aExactlyOneFinalOutcomePerRevision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mForceReview(s)
	profile := validIndividual()
	profile["import_intent"] = true
	profile["export_intent"] = false
	profile["expected_refund"] = "0.00"
	approved := approveNewProfile(t, s, "individual", profile)
	if approved.Risk == nil || approved.Risk.Band != countrypack.RiskOutcomeStandard {
		t.Fatalf("initial risk = %+v", approved.Risk)
	}
	r12aAssertRepeatPersistKeepsOneOutcome(t, s, approved)

	r12aAssertAmendmentAddsSecondOutcome(t, s, approved)
}

func r12aAssertRepeatPersistKeepsOneOutcome(t *testing.T, s *testServer, approved Application) {
	t.Helper()
	ctx := t.Context()
	for attempt := 0; attempt < 2; attempt++ {
		var repeated *RiskAssessment
		err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			repeated, err = s.svc.persistFinalRisk(ctx, tx, riskPersistInput{
				app: approved, partyRef: approved.Party, profileRevision: 1,
				actor: domain.PrincipalID("principal-checker-a"), now: fixedInstant, requestID: "repeat-risk",
			})
			return err
		})
		if err != nil {
			t.Fatalf("repeat persist attempt %d: %v", attempt, err)
		}
		if repeated.Revision != 1 || repeated.Band != approved.Risk.Band {
			t.Fatalf("repeat outcome = %+v", repeated)
		}
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM risk_assessment WHERE subject=$1 AND revision=1`, approved.Party); got != 1 {
		t.Fatalf("final outcomes for revision 1 = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target=$1 AND action=$2 AND target_revision=1`,
		approved.Party, ActionRiskAssessed); got != 1 {
		t.Fatalf("risk history rows for revision 1 = %d, want 1", got)
	}
}

func r12aAssertAmendmentAddsSecondOutcome(t *testing.T, s *testServer, approved Application) {
	t.Helper()
	amended := validIndividual()
	amended["import_intent"] = true
	amended["export_intent"] = false
	amended["expected_refund"] = "50000.00"
	amendment := createDraft(t, s, tokenOwner, "individual", "profile_amendment", amended)
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	second := decodeApp(t, approveRec)
	if second.Risk == nil || second.Risk.Revision != 2 || !second.Risk.IsReview() ||
		!hasRiskReason(second.Risk.Reasons, countrypack.ReasonNewImporterExpectedRefund) {
		t.Fatalf("revision 2 risk = %+v", second.Risk)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM risk_assessment WHERE subject=$1`, approved.Party); got != 2 {
		t.Fatalf("final outcomes across revisions = %d, want 2", got)
	}
	if got := scalarString(t, s.store,
		`SELECT band FROM risk_assessment WHERE subject=$1 AND revision=1`, approved.Party); got != countrypack.RiskOutcomeStandard {
		t.Fatalf("revision 1 overwritten with %q", got)
	}
	if got := scalarString(t, s.store,
		`SELECT band FROM risk_assessment WHERE subject=$1 AND revision=2`, approved.Party); got != countrypack.RiskOutcomeReview {
		t.Fatalf("revision 2 band = %q", got)
	}
	replayRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, replayRec, http.StatusConflict)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM risk_assessment WHERE subject=$1`, approved.Party); got != 2 {
		t.Fatalf("repeated approval added outcome: %d", got)
	}
}

func r12aAssertPreviewMatchesFinal(t *testing.T, s *testServer, setup func(*testing.T, *testServer), makeProfile func() map[string]any) {
	t.Helper()
	if setup != nil {
		setup(t, s)
	}
	profile := makeProfile()
	draft := createDraft(t, s, tokenOwner, "organisation", "full", profile)
	submitRec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, submitRec, http.StatusOK)
	preview := decodeApp(t, submitRec).RiskPreview
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	final := decodeApp(t, approveRec).Risk
	if preview == nil || final == nil {
		t.Fatalf("preview=%+v final=%+v", preview, final)
	}
	if preview.Band != final.Band || !reflect.DeepEqual(preview.Reasons, final.Reasons) ||
		preview.RuleID != final.RuleID || preview.PackVersion != final.PackVersion {
		t.Fatalf("preview %+v differs from final %+v", preview, final)
	}
	if preview.AssessedAt.IsZero() || final.AssessedAt.IsZero() {
		t.Fatal("assessment timestamp missing")
	}
}

func TestR12aPreviewAndFinalDecisionsConsistent(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		profile func() map[string]any
		setup   func(*testing.T, *testServer)
	}{
		{
			name: "refund review",
			profile: func() map[string]any {
				p := validOrganisation()
				p["import_intent"] = true
				p["expected_refund"] = "50000.00"
				return p
			},
		},
		{
			name: "below refund standard",
			profile: func() map[string]any {
				p := validOrganisation()
				p["import_intent"] = true
				p["expected_refund"] = "49999.99"
				return p
			},
		},
		{
			name: "shell review",
			profile: func() map[string]any {
				p := validOrganisation()
				p["incorporation_date"] = "2026-12-01"
				p["annual_turnover"] = "0.00"
				p["employee_count"] = 0
				p["expected_refund"] = "0.00"
				p["import_intent"] = true
				return p
			},
			setup: func(t *testing.T, s *testServer) {
				t.Helper()
				acceptNewCompany(t, s, "00001234", "Example Holdings Ltd", "2026-12-01")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			r12aAssertPreviewMatchesFinal(t, s, tc.setup, tc.profile)
		})
	}
}
