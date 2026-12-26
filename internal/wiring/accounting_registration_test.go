package wiring

import (
	"errors"
	"log/slog"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestAccountingRegistrationDelivery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, registry, _, ledger := openAccountingModuleStores(t)
	svc := &fakeSnapshotService{snapshot: registration.Snapshot{
		RegistrationReference: wiringRegistration, TaxpayerReference: wiringTaxpayer, Office: "A",
		DatedFacts: &registration.DatedFacts{ParentState: "active", Type: "vat", State: "active", Revision: 2},
	}}
	dispatcher, err := buildEventDeliveryWithModules(registry,
		deliveryModuleStores{accounting: ledger, registrations: svc},
		clock.NewFixedClock(filingInboxInstant), func(string) string { return "" }, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	checkAccountingLookupFailures(t, ledger)
	deliver := func(tr outbox.Transition) {
		t.Helper()
		tr.Time = filingInboxInstant
		event, err := outbox.AppendTransition(ctx, registry, tr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dispatcher.DispatchDue(ctx); err != nil {
			t.Fatal(err)
		}
		got, found, err := dispatcher.Delivery(ctx, accountingRegistrationDestination, event.ID)
		if err != nil || !found || got.State != delivery.StateAcknowledged {
			t.Fatalf("%s delivery = %+v, found=%t, err=%v", tr.Action, got, found, err)
		}
	}
	deliver(outbox.Transition{
		Subject: wiringRegistration, Action: registration.ActionTypeRegistrationActivated,
		PreviousState: "approved", NextState: "active", Revision: 2,
	})
	var accountRevision int
	err = ledger.QueryRow(ctx, `SELECT revision FROM taxpayer_account
		WHERE registration_reference = $1 AND taxpayer_reference = $2 AND tax_type = 'vat' AND currency = $3`,
		wiringRegistration, wiringTaxpayer, wiringCurrency).Scan(&accountRevision)
	if err != nil || accountRevision != 0 {
		t.Fatalf("account revision after activation = %d, %v, want 0", accountRevision, err)
	}
	deliver(outbox.Transition{
		Subject: "transfer-1", Action: registration.ActionTransferAccepted,
		TaxpayerReference: wiringTaxpayer, PreviousState: "transferred", NextState: "accepted", Office: "B", Revision: 4,
	})
	deliver(outbox.Transition{
		Subject: "party-1", Action: registration.ActionOfficeAssigned,
		TaxpayerReference: wiringTaxpayer, PreviousState: "Z", NextState: "A", Office: "A", Revision: 3,
	})
	var office string
	var revision int
	err = ledger.QueryRow(ctx, `SELECT office, registry_revision FROM registration_view
		WHERE registration_reference = $1 AND taxpayer_reference = $2 AND tax_type = 'vat'`,
		wiringRegistration, wiringTaxpayer).Scan(&office, &revision)
	if err != nil || office != "B" || revision != 4 {
		t.Fatalf("transferred registration office/revision = %q/%d, %v", office, revision, err)
	}
}

func TestAccountingRegistrationStatusChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		action, target, next, parent, taxType string
	}{
		{registration.ActionTaxpayerDormant, wiringTaxpayer, "dormant", "dormant", ""},
		{registration.ActionTypeRegistrationClosed, wiringRegistration, "closed", "", "closed"},
		{outbox.ActionSuspensionExecuted, "case-1", "notified", "", registration.TypeRegistrationStateSuspended},
	} {
		event := outbox.NewEvent(outbox.Transition{
			Action: tc.action, Subject: tc.target, Revision: 2, NextState: tc.next, Time: filingInboxInstant,
		}, 1)
		if tc.action == outbox.ActionSuspensionExecuted {
			event.Data.RegistrationReference = wiringRegistration
		}
		change, err := accountingRegistrationChange(event)
		if err != nil || change.RegistrationStatus != tc.parent || change.TaxTypeStatus != tc.taxType {
			t.Fatalf("%s status change = %+v, %v", tc.action, change, err)
		}
		if tc.parent != "" && change.TaxpayerReference != wiringTaxpayer ||
			tc.taxType != "" && change.RegistrationReference != wiringRegistration {
			t.Fatalf("%s has wrong scope: %+v", tc.action, change)
		}
	}
}

func checkAccountingLookupFailures(t *testing.T, ledger *store.Store) {
	t.Helper()
	_, pack := wiringPack(t)
	event := outbox.NewEvent(outbox.Transition{
		Subject: wiringRegistration, Action: registration.ActionTypeRegistrationActivated,
		PreviousState: "approved", NextState: "active", Revision: 2, Time: filingInboxInstant,
	}, 1)
	for _, svc := range []registrationSnapshotService{nil, &fakeSnapshotService{err: errors.New("unavailable")}, &fakeSnapshotService{}} {
		dest := accountingRegistrationView(ledger, svc, pack)
		if err := dest.Sender.Send(t.Context(), dest.ID, event); err == nil {
			t.Fatalf("accepted activation without registry evidence from %T", svc)
		}
	}
	event.Data.SchemaVersion = 99
	dest := accountingRegistrationView(ledger, nil, pack)
	if err := dest.Sender.Send(t.Context(), dest.ID, event); !errors.Is(err, domain.ErrUnknownVersion) {
		t.Fatalf("unexpected activation schema error: %v", err)
	}
}
