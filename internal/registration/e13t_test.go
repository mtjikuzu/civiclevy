package registration

import (
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func calendarVATBusiness(t *testing.T, months int) (*testServer, string) {
	t.Helper()
	s := newTestServer(t)
	useMutableClock(t, s).Set(time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC))
	startPolicy(t, s, countrypack.TaxTypeVAT).VATStartMonths = &months
	tin := approveBusiness(t, s, "000000983", "Jo", "Hill", "600000.00", []any{}).Taxpayer.TIN
	return s, tin
}

func TestE13tVATCalendarApprovalSchedulesActivation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		months       int
		early, start string
	}{
		{1, "2026-06-30", "2026-07-01"},
		{2, "2026-07-01", "2026-08-01"},
	} {
		t.Run(tc.start, func(t *testing.T) {
			t.Parallel()
			s, tin := calendarVATBusiness(t, tc.months)
			body := requestTaxTypesBody(t, []any{map[string]any{"type": "vat", "requested_start": tc.early}})
			rec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin), body, "")
			assertStatus(t, rec, http.StatusUnprocessableEntity)
			reg := createLaterTypeBatch(t, s, tokenOwner, tin, map[string]any{"type": "vat"}).Registrations[0]
			rec = s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, reg.Reference, "approve"), approveBody(t, 1), "")
			assertStatus(t, rec, http.StatusOK)
			if got := decodeTypeRegistration(t, rec); got.State != TypeRegistrationStateApproved || got.EffectiveStart != tc.start || reg.RequestedStart != tc.start {
				t.Fatal(reg, got)
			}
			if r7cRunDueWork(t, s, tc.early).ActivatedCount != 0 || r7cRunDueWork(t, s, tc.start).ActivatedCount != 1 || r7cRunDueWork(t, s, tc.start).ActivatedCount != 0 {
				t.Fatal("expected activation once on", tc.start)
			}
			// Durable outcome: the early start was refused and audited; the stored start is the calendar date;
			// activation happened once, with one history row and one outbox event.
			wantRows(t, "early start refusal audit", scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action = 'refusal' AND reason = 'validation_failed'`), 1)
			wantRows(t, "stored start", scalarInt(t, s.store, `SELECT count(*) FROM type_registration WHERE reference = $1 AND state = 'active' AND effective_start = $2::date`, reg.Reference, tc.start), 1)
			wantRows(t, "approval history", historyRows(t, s, reg.Reference, "type_registration_approved"), 1)
			wantRows(t, "activation history", historyRows(t, s, reg.Reference, "type_registration_activated"), 1)
			wantRows(t, "activation outbox", outboxRows(t, s, reg.Reference, "io.civiclevy.registry.type_registration_activated"), 1)
		})
	}
}

func TestE13tSecondMonthVATPreservesCompulsoryOrder(t *testing.T) {
	t.Parallel()
	s, tin := calendarVATBusiness(t, 2)
	const statutory = "2026-04-01"
	body := mustJSON(t, map[string]any{"selections": []any{map[string]any{"type": "vat"}}, "compulsory": e6aCompulsory(e6aEvidence, statutory)})
	rec := s.request(t, tokenMakerA, http.MethodPost, laterTaxTypesPath(tin), body, "")
	assertStatus(t, rec, http.StatusOK)
	ref := decodeTypeBatch(t, rec).Registrations[0].Reference
	rec = s.request(t, tokenSupervisor, http.MethodPost, typeActionPath(tin, ref, "approve"), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	if got := decodeTypeRegistration(t, rec); got.State != TypeRegistrationStateActive || got.EffectiveStart != statutory {
		t.Fatal(got)
	}
	// Durable outcome: the order's April start is stored, activation is in history and the outbox, and the
	// compulsory registration notice event was emitted for the registration.
	wantRows(t, "stored start", scalarInt(t, s.store, `SELECT count(*) FROM type_registration WHERE reference = $1 AND state = 'active' AND effective_start = $2::date`, ref, statutory), 1)
	wantRows(t, "activation history", historyRows(t, s, ref, "type_registration_activated"), 1)
	wantRows(t, "activation outbox", outboxRows(t, s, ref, "io.civiclevy.registry.type_registration_activated"), 1)
	wantRows(t, "compulsory notice outbox", outboxRows(t, s, "compulsory-registration:"+ref, "io.civiclevy.registry.compulsory_registration_notice"), 1)
}

func TestE13tDigitalVATWaitsForCalendarStart(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	months := 1
	startPolicy(t, s, countrypack.TaxTypeVAT).VATStartMonths = &months
	ref := submitDigital(t, s, "supplier")
	assertReviewClaim(t, s, "")
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	if r7cRunDueWork(t, s, "2027-01-01").ActivatedCount != 1 {
		t.Fatal("expected scheduled digital VAT activation")
	}
}
