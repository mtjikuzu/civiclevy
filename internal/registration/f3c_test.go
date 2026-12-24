package registration

import (
	"testing"
	"time"
)

func TestF3cProposalsEmitStatusFactsWithCessationDay(t *testing.T) {
	t.Parallel()
	t.Run("taxpayer deregistration", func(t *testing.T) {
		t.Parallel()
		fx := newE4bFixture(t, "000000991", "Nora", "North")
		statusReq := e4bProposeDeregistration(t, fx, "CESS-F3C-TAXPAYER")
		var count int
		if err := fx.s.store.QueryRow(t.Context(),
			`SELECT count(*) FROM domain_events_outbox
			 WHERE event_type = 'io.civiclevy.registry.taxpayer_status_proposed'
			   AND data->>'target' = $1 AND data->>'taxpayer_reference' = $1
			   AND data->>'effective_date' = '2026-06-18'
			   AND data->>'action' = 'taxpayer_status_proposed'`,
			fx.app.TaxpayerRef).Scan(&count); err != nil {
			t.Fatalf("query taxpayer status event: %v", err)
		}
		if count != 1 {
			t.Fatalf("taxpayer_status_proposed events = %d, want 1 for case %s", count, statusReq.Reference)
		}
	})
	t.Run("type closure", func(t *testing.T) {
		t.Parallel()
		fx := newE4hFixture(t, "000000992", "Omar", "Orchard", "2026-06-01")
		fx.clock.Set(time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC))
		refreshBalances(t, fx.s, fx.vat.Reference)
		statusReq := e4hProposeClose(t, fx, "CESS-F3C-TYPE", "2026-06-18")
		var count int
		if err := fx.s.store.QueryRow(t.Context(),
			`SELECT count(*) FROM domain_events_outbox
			 WHERE event_type = 'io.civiclevy.registry.type_status_proposed'
			   AND data->>'target' = $1 AND data->>'registration_reference' = $1
			   AND data->>'taxpayer_reference' = $2
			   AND data->>'effective_date' = '2026-06-18'
			   AND data->>'action' = 'type_status_proposed'`,
			fx.vat.Reference, fx.app.TaxpayerRef).Scan(&count); err != nil {
			t.Fatalf("query type status event: %v", err)
		}
		if count != 1 {
			t.Fatalf("type_status_proposed events = %d, want 1 for case %s", count, statusReq.Reference)
		}
	})
}
