package registration

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func TestE13uMissingIncomeCadenceBlocksOnceAndRetries(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	tin := e7bApproveOrganisation(t, s, validOrganisation()).Taxpayer.TIN
	const day = "2026-12-18"
	batch := createLaterTypeBatch(t, s, tokenOwner, tin, map[string]any{"type": "income_tax", "requested_start": day})
	ref := batch.Registrations[0].Reference
	rec := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "approve"), approveBody(t, 1), "")
	assertStatus(t, rec, 200)
	tax := startPolicy(t, s, countrypack.TaxTypeIncome)
	tax.Frequency = ""
	for range 2 {
		if got := r7cRunDueWork(t, s, day); got.BlockedCount != 1 || got.ActivatedCount != 0 {
			t.Fatal(got)
		}
	}
	if got := scalarString(t, s.store, "SELECT string_agg(reason, ',') FROM type_registration_activation_block WHERE registration=$1", ref); got != "missing_filing_cadence" {
		t.Fatal(got)
	}
	reg := loadTypeRegistrationByRef(t, s, tin, ref)
	if reg.State != TypeRegistrationStateApproved || reg.Frequency != "" || reg.FirstPeriodStart != "" || reg.FirstPeriodEnd != "" {
		t.Fatal(reg)
	}
	// Durable outcome of the block: one block row for the day despite two runs, no monthly fallback period
	// stored, and no activation history or event yet.
	wantRows(t, "block rows", scalarInt(t, s.store, `SELECT count(*) FROM type_registration_activation_block WHERE registration = $1 AND day = $2::date`, ref, day), 1)
	wantRows(t, "stored cadence", scalarInt(t, s.store, `SELECT count(*) FROM type_registration WHERE reference = $1 AND state = 'approved' AND frequency IS NULL AND first_period_start IS NULL AND first_period_end IS NULL`, ref), 1)
	wantRows(t, "activation history before fix", historyRows(t, s, ref, "type_registration_activated"), 0)
	wantRows(t, "activation outbox before fix", outboxRows(t, s, ref, "io.civiclevy.registry.type_registration_activated"), 0)
	tax.Frequency = "annual"
	if got := r7cRunDueWork(t, s, "2026-12-19"); got.ActivatedCount != 1 {
		t.Fatal(got)
	}
	reg = loadTypeRegistrationByRef(t, s, tin, ref)
	if reg.Frequency != "annual" || reg.FirstPeriodStart != day || reg.FirstPeriodEnd != "2026-12-31" {
		t.Fatal(reg)
	}
	// The retry activated it once, with the annual first period clipped to the effective start.
	wantRows(t, "stored annual period", scalarInt(t, s.store, `SELECT count(*) FROM type_registration WHERE reference = $1 AND state = 'active' AND frequency = 'annual' AND first_period_start = $2::date AND first_period_end = '2026-12-31'`, ref, day), 1)
	wantRows(t, "activation history after fix", historyRows(t, s, ref, "type_registration_activated"), 1)
	wantRows(t, "activation outbox after fix", outboxRows(t, s, ref, "io.civiclevy.registry.type_registration_activated"), 1)
}

func TestE13uDormantAndExemptCorporateIncomeHaveNoRecurringSchedule(t *testing.T) {
	t.Parallel()
	for _, category := range []string{"dormant", "non_profit"} {
		t.Run(category, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			tin := e7bApproveOrganisation(t, s, validOrganisation()).Taxpayer.TIN
			details := map[string]any{"category": category}
			if category == "non_profit" {
				details["exemption_evidence"] = "EX-123"
			}
			batch := createLaterTypeBatch(t, s, tokenOwner, tin, map[string]any{"type": "income_tax", "details": details})
			ref := batch.Registrations[0].Reference
			rec := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "approve"), approveBody(t, 1), "")
			assertStatus(t, rec, 200)
			reg := loadTypeRegistrationByRef(t, s, tin, ref)
			event := e6aLoadEvent(t, s, outbox.ActionFilingRegistrationStart)
			if reg.State != TypeRegistrationStateActive || reg.Frequency != "" || reg.FirstPeriodStart != "" || reg.FirstPeriodEnd != "" || event.Data.FilingCadence != "non_regular" {
				t.Fatal(reg, event)
			}
			// Stored: no recurring cadence and no first period; activation recorded once in history and the outbox.
			wantRows(t, "stored cadence", scalarInt(t, s.store, `SELECT count(*) FROM type_registration WHERE reference = $1 AND state = 'active' AND frequency IS NULL AND first_period_start IS NULL AND first_period_end IS NULL`, ref), 1)
			wantRows(t, "activation history", historyRows(t, s, ref, "type_registration_activated"), 1)
			wantRows(t, "activation outbox", outboxRows(t, s, ref, "io.civiclevy.registry.type_registration_activated"), 1)
			wantRows(t, "block rows", scalarInt(t, s.store, `SELECT count(*) FROM type_registration_activation_block WHERE registration = $1`, ref), 0)
		})
	}
}

func TestE13uJulyVATAndFiscalYearCadences(t *testing.T) {
	t.Parallel()
	for frequency, count := range map[string]int{"monthly": 12, "every_two_months": 6, "quarterly": 4, "semi_annual": 2, "annual": 1, "occasional": 0, "non_regular": 0} {
		t.Run(frequency, func(t *testing.T) {
			t.Parallel()
			start := time.Date(2026, time.July, 1, 0, 0, 0, 0, time.UTC)
			periods, day := countFiscalPeriods(t, start, frequency)
			if periods != count || count > 0 && !day.Equal(start.AddDate(1, 0, 0)) {
				t.Fatal(periods, day)
			}
		})
	}
}

func countFiscalPeriods(t *testing.T, start time.Time, frequency string) (int, time.Time) {
	t.Helper()
	day := start
	periods := 0
	for day.Before(start.AddDate(1, 0, 0)) {
		first, next, err := filingPeriodBounds(day.Format(time.DateOnly), frequency, "06-30")
		if err != nil {
			t.Fatal(err)
		}
		if next == "" {
			break
		}
		if first != day.Format(time.DateOnly) || next <= first {
			t.Fatal(first, next)
		}
		day, err = parseDay(next)
		if err != nil {
			t.Fatal(err)
		}
		periods++
	}
	return periods, day
}

func TestE13uMonthlyVATStartsFirstJuly(t *testing.T) {
	t.Parallel()
	s, tin := calendarVATBusiness(t, 1)
	reg := createLaterTypeBatch(t, s, tokenOwner, tin, map[string]any{"type": "vat"}).Registrations[0]
	rec := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, reg.Reference, "approve"), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	const day = "2026-07-01"
	result := r7cRunDueWork(t, s, day)
	if len(result.Activated) != 1 {
		t.Fatal(result)
	}
	got := result.Activated[0]
	if got.FirstPeriodStart != day || got.FirstPeriodEnd != "2026-07-31" || got.Frequency != "monthly" {
		t.Fatal(got)
	}
	wantRows(t, "stored monthly period", scalarInt(t, s.store, `SELECT count(*) FROM type_registration WHERE reference = $1 AND state = 'active' AND frequency = 'monthly' AND first_period_start = '2026-07-01' AND first_period_end = '2026-07-31'`, reg.Reference), 1)
	wantRows(t, "activation history", historyRows(t, s, reg.Reference, "type_registration_activated"), 1)
	wantRows(t, "activation outbox", outboxRows(t, s, reg.Reference, "io.civiclevy.registry.type_registration_activated"), 1)
}

func TestE13uFiscalBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ day, end, frequency, first, next string }{
		{"2028-02-29", "06-30", "quarterly", "2028-01-01", "2028-04-01"},
		{"2026-03-01", "06-15", "semi_annual", "2025-12-16", "2026-06-16"},
		{"2026-03-01", "02-29", "annual", "2026-03-01", "2027-03-01"},
	} {
		start, next, err := filingPeriodBounds(tc.day, tc.frequency, tc.end)
		if err != nil || start != tc.first || next != tc.next {
			t.Fatal(tc, start, next, err)
		}
	}
}

func TestE13uApprovedExceptionOverridesPackOnlyWhenEffective(t *testing.T) {
	t.Parallel()
	f := proposeException(t, tokenMakerA, "paye", "non_regular", "2026-06-01")
	f.openPeriod(t, "2026-06")
	f.act(t, tokenSupervisor, "recommend", 1, 200)
	f.act(t, commissionerToken, "approve", 2, 200)
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		for day, want := range map[string]string{"2026-06-30": "monthly", "2026-07-01": ""} {
			frequency, ok, err := f.svc.activationCadence(ctx, tx, f.reg, day)
			if err != nil {
				return err
			}
			if !ok || frequency != want {
				t.Errorf("%s got %q, configured %v", day, frequency, ok)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
