package accounting_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const (
	viewRegistration = "reg-1"
	viewTaxpayer     = "taxpayer-1"
	viewActive       = "active"
	viewSuspended    = "suspended"
)

func registrationStore(t *testing.T) *accounting.Store {
	t.Helper()
	ctx := t.Context()
	st, err := accounting.OpenStore(ctx, storetest.AccountingURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestRegistrationView(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := registrationStore(t)
	lookupErr := errors.New("registry unavailable")
	calls := 0
	row := accounting.RegistrationView{
		RegistrationReference: viewRegistration, TaxpayerReference: viewTaxpayer,
		TaxType: "vat", Office: "A", RegistrationStatus: viewActive, TaxTypeStatus: viewActive, RegistryRevision: 2,
	}
	pack := &countrypack.Pack{Currency: "local"}
	receiver := accounting.RegistrationReceiver{Store: st, Pack: pack, Lookup: func(context.Context, string) (accounting.RegistrationView, error) {
		calls++
		return row, lookupErr
	}}
	receive := func(event accounting.RegistrationEvent) {
		t.Helper()
		if err := receiver.Receive(ctx, event); err != nil {
			t.Fatalf("receive %s: %v", event.ID, err)
		}
	}

	start := accounting.RegistrationEvent{ID: "filing-start", RegistrationReference: viewRegistration, Revision: 2, Start: true}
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
	err := st.QueryRow(ctx, `SELECT count(*), (SELECT count(*) FROM inbox_event) FROM registration_view`).Scan(&rows, &events)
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
	activation := accounting.RegistrationEvent{ID: "late-activation", RegistrationReference: viewRegistration, Revision: 2, Activated: true}
	mismatch := activation
	mismatch.TaxpayerReference = other.TaxpayerReference
	if err := receiver.Receive(ctx, mismatch); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("late activation with mismatched identity = %v", err)
	}
	assertAccountCount(t, st, 0)
	receive(activation)
	receive(activation)
	assertAccountCount(t, st, 1)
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

func TestActivationReusesAccountOpenedByFirstPosting(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := registrationStore(t)
	pack := &countrypack.Pack{Currency: "local"}
	key := accounting.AccountKey{Registration: viewRegistration, TaxType: "vat", Currency: pack.Currency}
	var first accounting.TaxpayerAccount
	if err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		account, err := accounting.FindOrOpenAccount(ctx, tx, pack, key, viewTaxpayer)
		first = account
		return err
	}); err != nil {
		t.Fatal(err)
	}
	row := accounting.RegistrationView{
		RegistrationReference: key.Registration, TaxpayerReference: "wrong-owner",
		TaxType: key.TaxType, Office: "A", RegistrationStatus: viewActive, TaxTypeStatus: viewActive, RegistryRevision: 2,
	}
	receiver := accounting.RegistrationReceiver{Store: st, Pack: pack, Lookup: func(context.Context, string) (accounting.RegistrationView, error) {
		return row, nil
	}}
	event := accounting.RegistrationEvent{ID: "activation", RegistrationReference: key.Registration, Revision: 2, Activated: true}
	if err := receiver.Receive(ctx, event); !errors.Is(err, accounting.ErrAccountTaxpayerMismatch) {
		t.Fatalf("activation for a different taxpayer returned %v", err)
	}
	row.TaxpayerReference = viewTaxpayer
	row.Office = ""
	var constraint *pgconn.PgError
	if err := receiver.Receive(ctx, event); !errors.As(err, &constraint) || constraint.Code != "23514" {
		t.Fatalf("activation without a required office returned %v, want a check violation", err)
	}
	row.Office = "A"
	if err := receiver.Receive(ctx, event); err != nil {
		t.Fatal(err)
	}
	assertRegistrationView(t, st, row)
	assertAccountCount(t, st, 1)
	var got accounting.TaxpayerAccount
	err := st.QueryRow(ctx, "SELECT id, account_reference, revision FROM taxpayer_account").Scan(&got.ID, &got.Reference, &got.Revision)
	if err != nil || got != first {
		t.Fatalf("account after activation = %+v, %v, want %+v", got, err, first)
	}
}

func assertAccountCount(t *testing.T, st *accounting.Store, want int) {
	t.Helper()
	var got int
	if err := st.QueryRow(t.Context(), "SELECT count(*) FROM taxpayer_account").Scan(&got); err != nil || got != want {
		t.Fatalf("taxpayer accounts = %d, %v, want %d", got, err, want)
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
