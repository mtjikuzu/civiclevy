package registration

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
)

func e2oCompany(t *testing.T, next string) (*testServer, Application, string) {
	t.Helper()
	s := newTestServer(t)
	approved := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	e2mForceReview(s)
	draft := createDraft(t, s, tokenOwner, "organisation", PurposeProfileAmendment, e2gCompanyProfile("6201", next, "1 Main St"))
	return s, approved, draft.Reference
}

func TestE2oNineteenMonthsRefusedKeepsFebruaryYearEnd(t *testing.T) {
	t.Parallel()
	// At 15 December the next September closes 19 months after February.
	s, approved, ref := e2oCompany(t, "09-30")
	rec := e2iSubmitComplete(t, s, ref)
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), "year_end_period_too_long") {
		t.Fatal(rec.Body.String())
	}
	e2oAssertUnchanged(t, s, approved, ref)
}

func e2oAssertUnchanged(t *testing.T, s *testServer, approved Application, ref string) {
	t.Helper()
	if got := scalarString(t, s.store, `SELECT profile->>'financial_year_end' FROM party_profile_version WHERE party=$1 ORDER BY revision DESC LIMIT 1`, approved.Party); got != "02-28" {
		t.Fatalf("current year end = %s", got)
	}
	if len(e2gRequests(t, s, ref, outbound.KindYearEndChange)) != 0 {
		t.Fatal("refusal queued Filing work")
	}
}

func TestE2oShortPeriodWarnsAndSendsOneTenMonthInstruction(t *testing.T) {
	t.Parallel()
	s, _, ref := e2oCompany(t, "12-31")
	rec := e2iSubmitComplete(t, s, ref)
	assertStatus(t, rec, http.StatusOK)
	want := domain.YearEndPeriod{Start: "2026-03-01", End: "2026-12-31", Months: 10}
	submitted := decodeApp(t, rec)
	if submitted.YearEndPeriod == nil || *submitted.YearEndPeriod != want || !slices.Equal(submitted.Warnings, []string{"short_period", "no_active_income_tax"}) {
		t.Fatalf("period = %+v warnings = %v", submitted.YearEndPeriod, submitted.Warnings)
	}
	rec = s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	event := e2jLoadYearEndEvent(t, s, ref)
	consumer := NewYearEndFilingConsumer(s.store, s.clock)
	if err := consumer.Receive(t.Context(), outbound.DestinationFiling, event); err != nil {
		t.Fatal(err)
	}
	instructions, err := consumer.Instructions(t.Context())
	if err != nil || len(instructions) != 1 || instructions[0].YearEndPeriod == nil || *instructions[0].YearEndPeriod != want || instructions[0].PreviousYearEnd != "02-28" || instructions[0].NewYearEnd != "12-31" {
		t.Fatalf("instructions = %+v, %v", instructions, err)
	}
}

func TestE2oApprovalRechecksEffectiveDate(t *testing.T) {
	t.Parallel()
	s, approved, ref := e2oCompany(t, "12-31")
	assertStatus(t, e2iSubmitComplete(t, s, ref), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), e2kApproveBody(t, 1, "2026-01-01"), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), "year_end_period_too_long") {
		t.Fatal(rec.Body.String())
	}
	e2oAssertUnchanged(t, s, approved, ref)
}

func TestE2oAtLimitWarnsAndRechecksOpenIncomePeriods(t *testing.T) {
	t.Parallel()
	s, approved, ref := e2oCompany(t, "08-31")
	sim := NewLocalFilingSimulation()
	s.svc.filing = sim
	activateTypes(t, s, approved.Taxpayer.TIN, fixedInstant.Format(time.DateOnly), "income_tax")
	sim.SeedReturn(approved.TaxpayerRef, "income_tax", e3aReturn("open", "2026-03-01", "2027-02-28", "2027-04-01"))
	rec := e2iSubmitComplete(t, s, ref)
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.YearEndPeriod == nil || app.YearEndPeriod.Months != 18 || !slices.Equal(app.Warnings, []string{"long_period", "open_income_periods_replaced"}) {
		t.Fatalf("period = %+v warnings = %v", app.YearEndPeriod, app.Warnings)
	}
	sim.MarkFiled(approved.TaxpayerRef, "income_tax", "open")
	rec = s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	if got := decodeApp(t, rec).Warnings; !slices.Equal(got, []string{"long_period"}) {
		t.Fatalf("warnings = %v", got)
	}
}

func TestE2oCalendarBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		previous, next, day, start, end string
		months                          int
	}{
		{"02-28", "12-31", "2026-12-31", "2026-03-01", "2026-12-31", 10},
		{"02-28", "09-30", "2026-12-15", "2026-03-01", "2027-09-30", 19},
		{"02-29", "12-31", "2024-03-01", "2024-03-01", "2024-12-31", 10},
		{"02-29", "12-31", "2025-03-01", "2025-03-01", "2025-12-31", 10},
		{"12-01", "12-31", "2026-12-15", "2026-12-02", "2026-12-31", 1},
		{"12-31", "12-01", "2026-12-01", "2026-01-01", "2026-12-01", 12},
	} {
		got, err := transitionalPeriod(tc.previous, tc.next, tc.day)
		if err != nil || got.Start != tc.start || got.End != tc.end || got.Months != tc.months {
			t.Errorf("%+v: got %+v, %v", tc, got, err)
		}
	}
}
