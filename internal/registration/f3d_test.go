package registration

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

type f3dStatusExpectation struct {
	action, target, registration, taxpayer, day string
}

func f3dAssertStatusEvent(t *testing.T, data map[string]any, want f3dStatusExpectation) {
	t.Helper()
	if data["action"] != want.action || data["target"] != want.target ||
		data["taxpayer_reference"] != want.taxpayer || data["effective_date"] != want.day ||
		data["target_kind"] == "" {
		t.Fatalf("%s event data = %+v, want target=%s taxpayer=%s day=%s",
			want.action, data, want.target, want.taxpayer, want.day)
	}
	if want.registration != "" {
		if data["registration_reference"] != want.registration {
			t.Fatalf("%s event registration_reference = %v, want %s",
				want.action, data["registration_reference"], want.registration)
		}
	}
	if revision, ok := data["revision"].(float64); !ok || revision < 1 {
		t.Fatalf("%s event revision = %v, want positive", want.action, data["revision"])
	}
}

func f3dOutboxEvent(t *testing.T, s *testServer, eventType, target string) map[string]any {
	t.Helper()
	var raw []byte
	if err := s.store.QueryRow(t.Context(),
		`SELECT data FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'target' = $2
		 ORDER BY id DESC LIMIT 1`, eventType, target).Scan(&raw); err != nil {
		t.Fatalf("read %s event for %s: %v", eventType, target, err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("decode %s event for %s: %v", eventType, target, err)
	}
	return data
}

func TestF3dTaxpayerRestoreFactsCarryIdentifiersAndDay(t *testing.T) {
	t.Parallel()
	t.Run("rejected", func(t *testing.T) {
		t.Parallel()
		fx := newE4bFixture(t, "000000993", "Nora", "North")
		statusReq := e4bProposeDeregistration(t, fx, "CESS-F3D-REJECT")
		rec := e4bDecide(t, fx, tokenCheckerA, statusReq.Reference, "reject", "insufficient", "")
		assertStatus(t, rec, http.StatusOK)
		day := localDay(fx.s.pack, fx.s.svc.clock.Now())
		data := f3dOutboxEvent(t, fx.s, "io.civiclevy.registry.taxpayer_status_rejected",
			fx.app.TaxpayerRef)
		f3dAssertStatusEvent(t, data, f3dStatusExpectation{
			action: ActionTaxpayerStatusRejected, target: fx.app.TaxpayerRef,
			taxpayer: fx.app.TaxpayerRef, day: day,
		})
	})
	t.Run("withdrawn", func(t *testing.T) {
		t.Parallel()
		fx := newE4bFixture(t, "000000994", "Owen", "Ore")
		statusReq := e4bProposeDeregistration(t, fx, "CESS-F3D-WITHDRAW")
		rec := e4bDecide(t, fx, tokenMakerA, statusReq.Reference, "withdraw", "continuing", "")
		assertStatus(t, rec, http.StatusOK)
		day := localDay(fx.s.pack, fx.s.svc.clock.Now())
		data := f3dOutboxEvent(t, fx.s, "io.civiclevy.registry.taxpayer_status_withdrawn",
			fx.app.TaxpayerRef)
		f3dAssertStatusEvent(t, data, f3dStatusExpectation{
			action: ActionTaxpayerStatusWithdrawn, target: fx.app.TaxpayerRef,
			taxpayer: fx.app.TaxpayerRef, day: day,
		})
	})
}

func TestF3dTypeRestoreFactsCarryIdentifiersAndDay(t *testing.T) {
	t.Parallel()
	t.Run("rejected", func(t *testing.T) {
		t.Parallel()
		fx := newE4hFixture(t, "000000995", "Pia", "Pine", "2026-06-01")
		fx.clock.Set(time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC))
		refreshBalances(t, fx.s, fx.vat.Reference)
		req := e4hProposeClose(t, fx, "CESS-F3D-TYPE-REJECT", "2026-06-18")
		rec := fx.s.request(t, tokenCheckerA, http.MethodPost,
			typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, req.Reference, "reject"),
			actionBody(t, 1, "insufficient evidence"), "")
		assertStatus(t, rec, http.StatusOK)
		day := localDay(fx.s.pack, fx.s.svc.clock.Now())
		data := f3dOutboxEvent(t, fx.s, "io.civiclevy.registry.type_status_rejected",
			fx.vat.Reference)
		f3dAssertStatusEvent(t, data, f3dStatusExpectation{
			action: ActionTypeStatusRejected, target: fx.vat.Reference,
			registration: fx.vat.Reference, taxpayer: fx.app.TaxpayerRef, day: day,
		})
	})
	t.Run("withdrawn", func(t *testing.T) {
		t.Parallel()
		fx := newE4hFixture(t, "000000996", "Quin", "Quill", "2026-06-01")
		fx.clock.Set(time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC))
		refreshBalances(t, fx.s, fx.vat.Reference)
		req := e4hProposeClose(t, fx, "CESS-F3D-TYPE-WITHDRAW", "2026-06-18")
		rec := fx.s.request(t, tokenMakerA, http.MethodPost,
			typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, req.Reference, "withdraw"),
			actionBody(t, 1, "continuing"), "")
		assertStatus(t, rec, http.StatusOK)
		day := localDay(fx.s.pack, fx.s.svc.clock.Now())
		data := f3dOutboxEvent(t, fx.s, "io.civiclevy.registry.type_status_cancelled",
			fx.vat.Reference)
		f3dAssertStatusEvent(t, data, f3dStatusExpectation{
			action: ActionTypeStatusCancelled, target: fx.vat.Reference,
			registration: fx.vat.Reference, taxpayer: fx.app.TaxpayerRef, day: day,
		})
	})
}
