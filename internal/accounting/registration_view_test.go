package accounting_test

import (
	"context"
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const (
	viewRegistration = "reg-1"
	viewTaxpayer     = "taxpayer-1"
	viewActive       = "active"
	viewSuspended    = "suspended"
)

func TestRegistrationView(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := accounting.OpenStore(ctx, storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}

	lookupErr := errors.New("registry unavailable")
	calls := 0
	row := accounting.RegistrationView{
		RegistrationReference: viewRegistration, TaxpayerReference: viewTaxpayer,
		TaxType: "vat", Office: "A", RegistrationStatus: viewActive, TaxTypeStatus: viewActive, RegistryRevision: 2,
	}
	receiver := accounting.RegistrationReceiver{Store: st, Lookup: func(context.Context, string) (accounting.RegistrationView, error) {
		calls++
		return row, lookupErr
	}}
	receive := func(event accounting.RegistrationEvent) {
		t.Helper()
		if err := receiver.Receive(ctx, event); err != nil {
			t.Fatalf("receive %s: %v", event.ID, err)
		}
	}

	start := accounting.RegistrationEvent{ID: "activation", RegistrationReference: viewRegistration, Revision: 2, Start: true}
	if err := receiver.Receive(ctx, start); !errors.Is(err, lookupErr) {
		t.Fatalf("failed lookup = %v, want rollback", err)
	}
	lookupErr = nil
	receive(start)
	receive(start)
	assertRegistrationView(t, st, row)
	if calls != 2 {
		t.Fatalf("snapshot lookups = %d, want one failed and one successful", calls)
	}
	var rows, events int
	err = st.QueryRow(ctx, `SELECT count(*), (SELECT count(*) FROM inbox_event) FROM registration_view`).Scan(&rows, &events)
	if err != nil || rows != 1 || events != 1 {
		t.Fatalf("view/inbox rows after replay = %d/%d, %v", rows, events, err)
	}

	want := row
	row.RegistrationReference, row.TaxType = "reg-2", "income"
	receive(accounting.RegistrationEvent{ID: "second", RegistrationReference: row.RegistrationReference, Revision: 2, Start: true})
	second := row
	row.RegistrationReference, row.TaxpayerReference = "reg-3", "taxpayer-2"
	receive(accounting.RegistrationEvent{ID: "other", RegistrationReference: row.RegistrationReference, Revision: 2, Start: true})
	other := row
	row = want

	receive(accounting.RegistrationEvent{ID: "transfer", TaxpayerReference: viewTaxpayer, Revision: 4, Office: "B"})
	want.Office, want.RegistryRevision = "B", 4
	assertRegistrationView(t, st, want)
	receive(accounting.RegistrationEvent{ID: "old", RegistrationReference: viewRegistration, Revision: 3, Office: "C"})
	lookupErr = errors.New("unexpected lookup for stale activation")
	start.ID = "late-activation"
	receive(start)
	assertRegistrationView(t, st, want)

	receive(accounting.RegistrationEvent{ID: "parent", TaxpayerReference: viewTaxpayer, Revision: 5, RegistrationStatus: viewSuspended})
	want.RegistrationStatus, want.RegistryRevision = viewSuspended, 5
	assertRegistrationView(t, st, want)
	receive(accounting.RegistrationEvent{ID: "type", RegistrationReference: viewRegistration, Revision: 5, TaxTypeStatus: viewSuspended})
	want.TaxTypeStatus = viewSuspended
	assertRegistrationView(t, st, want)
	second.Office, second.RegistrationStatus, second.RegistryRevision = "B", viewSuspended, 5
	assertRegistrationView(t, st, second)
	assertRegistrationView(t, st, other)

	unscoped := accounting.RegistrationEvent{ID: "unscoped", Revision: 6, Office: "C"}
	if err := receiver.Receive(ctx, unscoped); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("unscoped transfer = %v, want malformed payload", err)
	}
}

func assertRegistrationView(t *testing.T, st *accounting.Store, want accounting.RegistrationView) {
	t.Helper()
	var got accounting.RegistrationView
	err := st.QueryRow(t.Context(), `SELECT registration_reference, taxpayer_reference, tax_type, office,
		registration_status, tax_type_status, registry_revision FROM registration_view
		WHERE registration_reference = $1 AND tax_type = $2`, want.RegistrationReference, want.TaxType).
		Scan(&got.RegistrationReference, &got.TaxpayerReference, &got.TaxType, &got.Office,
			&got.RegistrationStatus, &got.TaxTypeStatus, &got.RegistryRevision)
	if err != nil || got != want {
		t.Fatalf("registration view = %+v, %v, want %+v", got, err, want)
	}
}
