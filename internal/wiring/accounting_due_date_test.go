package wiring

import (
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func TestAccountingReceivesFilingDueDateChange(t *testing.T) {
	t.Parallel()
	f := acctest.New(t)
	_, source, ledger, dispatcher := newAccountingDispatcher(t, "", f.Clock)
	_, err := ledger.Exec(t.Context(), `WITH account AS (
		INSERT INTO taxpayer_account (registration_reference,taxpayer_reference,tax_type,currency)
		VALUES ($1,$2,'vat',$3) RETURNING id
	), assessed AS (
		INSERT INTO liability (account_id,origin,origin_reference,period_start,period_end,settlement)
		SELECT id,'return','vat_monthly','2026-01-01','2026-02-01','open' FROM account RETURNING id
	)
	INSERT INTO liability_due_date (liability_id,due_on,statutory_due_on,cause,recorded_at)
	SELECT id,'2026-02-25','2026-02-20','first_posting',$4 FROM assessed`,
		f.Registration, f.Taxpayer, f.Pack.Currency, f.Clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	change := filing.ObligationDueDateChangedPayload{
		Obligation:      filing.ObligationReference(f.Registration, "vat_monthly", "2026-01-01"),
		PreviousDueDate: "2026-02-25", NewDueDate: "2026-03-10", Cause: filing.ObligationDueDateCauseExtension,
	}
	event, err := filing.NewEvent("due-change", filing.ActionObligationDueDateChanged, f.Registration, 1, 1, f.Clock.Now(), change)
	if err != nil {
		t.Fatal(err)
	}
	appendFilingTestEvent(t, source, event)
	assertAccountingDispatch(t, dispatcher, 1, 0)
	var ok bool
	err = ledger.QueryRow(t.Context(), `SELECT array_agg(due_on ORDER BY recorded_at,id)
		= ARRAY['2026-02-25','2026-03-10']::date[]
		AND bool_and(statutory_due_on='2026-02-20')
		AND bool_or(cause='extension' AND due_on='2026-03-10' AND recorded_at=$1)
		FROM liability_due_date`, f.Clock.Now()).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("due date history = %t, %v", ok, err)
	}
}

func TestAccountingDueDateChangeRequiresFilingSource(t *testing.T) {
	t.Parallel()
	c, pack := wiringPack(t)
	receiver, err := newAccountingReceiver(deliveryModuleStores{accounting: &accounting.Store{}}, c, pack, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	event := delivery.Event{Source: "other", Type: filing.EventType(filing.ActionObligationDueDateChanged)}
	if err := receiver.SendEvent(t.Context(), "accounting", event); !errors.Is(err, accounting.ErrSourceNotAuthorised) {
		t.Fatalf("unexpected source result = %v", err)
	}
}
