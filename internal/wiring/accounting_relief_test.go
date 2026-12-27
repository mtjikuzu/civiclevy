package wiring

import (
	"log/slog"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/simulated/enforcement"
)

func TestReliefHoldsSuspendChargesUntilLiftDay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base, registry, filing, ledger := openAccountingModuleStores(t)
	source, err := OpenEnforcementStore(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(source.Close)
	c := &accountingMutableClock{at: accountingHandoffRequest(t).FiledAt}
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := accounting.LoadChart(ctx, ledger, pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	finishHandoffImport(t, &Stores{Filing: filing, Accounting: ledger}, pack, c)
	stores := deliveryModuleStores{filing: filing, accounting: ledger, enforcement: source, accountingMode: AccountingModeReal}
	dispatcher, err := buildEventDeliveryWithModules(registry, stores, c, func(string) string { return "" }, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	seedAccountingWiringHandoff(t, registry, filing, c.Now())
	appendAccountingHandoffEvent(t, filing, "relief-assessment", 1, c.Now())
	for range 3 {
		assertAccountingDispatch(t, dispatcher, 1, 0)
	}

	sender := enforcement.NewReceiver(source, c)
	c.Set(time.Date(2027, 1, 31, 9, 0, 0, 0, time.UTC))
	placed, err := sender.PlaceHold(ctx, enforcement.ReliefHoldInput{
		HoldReference: "RELIEF-1", TaxpayerReference: wiringTaxpayer, TaxType: "vat",
		EffectiveAt: time.Date(2027, 1, 20, 9, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	assertEnforcementDispatch(t, dispatcher, 2)
	assertAccountingDelivery(t, dispatcher, placed.ID, delivery.StateAcknowledged, 1, "")
	charges := accounting.Charges{Store: ledger, Pack: pack, Clock: c}
	if err := charges.RunDaily(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, ledger, "SELECT count(*) FROM charge"); got != 0 {
		t.Fatalf("charges while held = %d, want none", got)
	}

	c.Set(time.Date(2027, 2, 1, 9, 0, 0, 0, time.UTC))
	_, err = sender.LiftHold(ctx, enforcement.ReliefHoldInput{
		HoldReference: "RELIEF-1", RegistrationReference: wiringRegistration, EffectiveAt: c.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	assertEnforcementDispatch(t, dispatcher, 2)
	if err := charges.RunDaily(ctx, ""); err != nil {
		t.Fatal(err)
	}
	// Only February's monthly penalty and one day's interest on 4,250,000 minor units.
	if got := countRows(t, ledger, `SELECT count(DISTINCT component) FROM charge WHERE covers_to='2027-02-01' AND
		((component='INTRES' AND posted_minor=1397) OR (component='LPPEN' AND posted_minor=425000))`); got != 2 {
		t.Fatalf("expected both charges from the lift day, got %d", got)
	}
}
