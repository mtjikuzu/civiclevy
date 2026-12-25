package wiring

import (
	"log/slog"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/simulated/enforcement"
)

func TestFilingConsumesReliefHoldsThroughProductionWiring(t *testing.T) {
	t.Parallel()
	_, registryStore, filingStore, enforcementStore := openEnforcementModuleStores(t)
	instant := time.Date(2027, 5, 20, 8, 30, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	_, pack := wiringPack(t)
	env := fullEnvironment(t)
	services, err := Build(registryStore, pack, c,
		func(key string) string { return env[key] }, slog.New(slog.DiscardHandler),
		WithFilingStore(filingStore), WithEnforcementStore(enforcementStore))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	receiver := enforcement.NewReceiver(enforcementStore, c)
	placedAt := time.Date(2027, 5, 20, 8, 0, 0, 0, time.UTC)
	placed, err := receiver.PlaceHold(t.Context(), enforcement.ReliefHoldInput{
		HoldReference:         "HOLD-WIRING-1",
		RegistrationReference: wiringRegistration,
		EffectiveAt:           placedAt,
	})
	if err != nil {
		t.Fatalf("PlaceHold: %v", err)
	}
	assertReliefDispatch(t, services, 1)
	assertReliefDelivery(t, services, placed.ID)
	holds := filing.NewReliefHolds(filingStore, pack)
	held, found, err := holds.Hold(t.Context(), "HOLD-WIRING-1")
	if err != nil || !found || !held.PlacedAt.Equal(placedAt) || !held.LiftedAt.IsZero() ||
		held.RegistrationReference != wiringRegistration {
		t.Fatalf("relief hold after placement = %+v found=%v err=%v", held, found, err)
	}
	checkpoint, found, err := holds.Checkpoint(t.Context(), filing.EnforcementSource)
	if err != nil || !found || !checkpoint.Equal(instant) {
		t.Fatalf("checkpoint = %s found=%v err=%v, want %s", checkpoint, found, err, instant)
	}

	liftedAt := time.Date(2027, 6, 1, 8, 0, 0, 0, time.UTC)
	lifted, err := receiver.LiftHold(t.Context(), enforcement.ReliefHoldInput{
		HoldReference:     "HOLD-WIRING-1",
		TaxpayerReference: wiringTaxpayer,
		TaxType:           "vat",
		EffectiveAt:       liftedAt,
	})
	if err != nil {
		t.Fatalf("LiftHold: %v", err)
	}
	assertReliefDispatch(t, services, 1)
	assertReliefDelivery(t, services, lifted.ID)
	held, found, err = holds.Hold(t.Context(), "HOLD-WIRING-1")
	if err != nil || !found || !held.PlacedAt.Equal(placedAt) || !held.LiftedAt.Equal(liftedAt) ||
		held.TaxpayerReference != wiringTaxpayer || held.TaxType != "vat" {
		t.Fatalf("relief hold after lift = %+v found=%v err=%v", held, found, err)
	}
	assertReliefDispatch(t, services, 0)
	if got := assertEnforcementCount(t, filingStore, `SELECT count(*) FROM relief_hold_view`); got != 1 {
		t.Fatalf("relief_hold_view rows = %d, want 1", got)
	}
	if got := assertEnforcementCount(t, filingStore, `SELECT count(*) FROM inbox_event`); got != 2 {
		t.Fatalf("inbox_event rows = %d, want 2", got)
	}
}

func assertReliefDispatch(t *testing.T, services *Services, acknowledged int) {
	t.Helper()
	result, err := services.Dispatcher.DispatchDue(t.Context())
	if err != nil || result.Acknowledged != acknowledged || result.Failed != 0 ||
		result.DeadLettered != 0 {
		t.Fatalf("DispatchDue = %+v, %v; want acknowledged=%d", result, err, acknowledged)
	}
}

func assertReliefDelivery(t *testing.T, services *Services, eventID string) {
	t.Helper()
	record, found, err := services.Dispatcher.Delivery(t.Context(), filing.Destination, eventID)
	if err != nil || !found || record.State != delivery.StateAcknowledged {
		t.Fatalf("filing delivery %s = %+v found=%v err=%v", eventID, record, found, err)
	}
}
