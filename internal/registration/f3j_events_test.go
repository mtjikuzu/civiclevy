package registration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func f3jOutboxData(t *testing.T, s *testServer, action, target string) map[string]any {
	t.Helper()
	var raw []byte
	err := s.store.QueryRow(t.Context(),
		`SELECT data FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'target' = $2 ORDER BY id DESC LIMIT 1`,
		"io.civiclevy.registry."+action, target).Scan(&raw)
	if err != nil {
		t.Fatalf("read %s outbox event for %s: %v", action, target, err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("decode %s outbox data: %v", action, err)
	}
	return data
}

func TestF3jAccreditationFactsCarryEffectiveDateTaxpayerTaxTypeAndRevision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	clk.Set(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))
	app := e10aApproveMission(t, s)
	initial := f3jOutboxData(t, s, ActionAccreditationApproved, app.Party)
	if initial["effective_date"] != "2026-05-01" ||
		initial["taxpayer_reference"] != app.Taxpayer.Reference ||
		initial["tax_type"] != "income_tax" {
		t.Fatalf("initial accreditation event = %+v", initial)
	}
	if rev, ok := initial["revision"].(float64); !ok || rev < 1 {
		t.Fatalf("initial accreditation revision = %v, want >= 1", initial["revision"])
	}
	clk.Set(time.Date(2026, 8, 1, 9, 0, 0, 0, time.UTC))
	e10aRunDueWorkHTTP(t, s, "req-f3j-accreditation-expiry")
	suspended := f3jOutboxData(t, s, ActionAccreditationSuspension, app.Party)
	if suspended["effective_date"] != "2026-08-01" ||
		suspended["taxpayer_reference"] != app.Taxpayer.Reference ||
		suspended["tax_type"] != "income_tax" ||
		suspended["next_state"] != accreditationStateSuspend {
		t.Fatalf("accreditation suspension event = %+v", suspended)
	}
	if rev, ok := suspended["revision"].(float64); !ok || rev < 1 {
		t.Fatalf("accreditation suspension revision = %v, want >= 1", suspended["revision"])
	}
}

func TestF3jDormancyFactCarriesEffectiveDateTaxpayerAndRevision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000251", "Zara", "Zoom", "500000.00", []any{})
	var revision int
	if err := s.store.QueryRow(t.Context(),
		`SELECT revision FROM taxpayer WHERE reference = $1`, app.TaxpayerRef).Scan(&revision); err != nil {
		t.Fatalf("read taxpayer revision: %v", err)
	}
	day := fixedInstant.AddDate(0, 0, 365).Format("2006-01-02")
	if err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := s.svc.transitionDormancy(ctx, tx, dormancyCheckInput{
			actor: ScheduledServicePrincipal(), requestID: "req-f3j-dormancy",
			candidate:    dormancyCandidate{Taxpayer: app.TaxpayerRef, TIN: app.Taxpayer.TIN, Office: "A"},
			activityDate: fixedInstant.Format("2006-01-02"), inactiveDays: 365,
			day: day, revision: revision, now: fixedInstant,
		})
		return err
	}); err != nil {
		t.Fatalf("transition dormancy: %v", err)
	}
	data := f3jOutboxData(t, s, ActionTaxpayerDormant, app.TaxpayerRef)
	if data["effective_date"] != day || data["taxpayer_reference"] != app.TaxpayerRef {
		t.Fatalf("dormancy event = %+v, want effective %s taxpayer %s", data, day, app.TaxpayerRef)
	}
	if rev, ok := data["revision"].(float64); !ok || rev < 1 {
		t.Fatalf("dormancy event revision = %v, want >= 1", data["revision"])
	}
}
