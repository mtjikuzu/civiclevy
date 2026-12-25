package wiring

import (
	"context"
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f2pWiringRegistration = "typereg-f2p-prepare"
	f2pWiringTaxpayer     = "taxpayer-f2p-prepare"
	f2pWiringTaxType      = "vat"
	f2pWiringThrough      = "2028-02-15"
)

func seedF2pPrepareView(t *testing.T, st *store.Store, registration, taxpayer, viewState string) {
	t.Helper()
	if _, err := st.Exec(t.Context(),
		`INSERT INTO registration_view
		 (registration_reference, taxpayer_reference, tin, tax_type,
		  parent_state, state, effective_start, frequency, fiscal_year_end,
		  view_state, revision)
		 VALUES ($1, $2, '000000777', $3, 'active', 'active', '2026-12-15',
		         'monthly', '12-31', $4, 1)`,
		registration, taxpayer, f2pWiringTaxType, viewState); err != nil {
		t.Fatalf("seed registration view %s: %v", registration, err)
	}
}

func f2pObligationFootprint(t *testing.T, st *store.Store) string {
	t.Helper()
	var footprint string
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE(string_agg(concat_ws(':', reference, registration_reference,
		            period_start, period_end, opens_on, statutory_due_date,
		            effective_due_date, state, revision), ','
		            ORDER BY registration_reference, period_start), '')
		 FROM obligation`).Scan(&footprint); err != nil {
		t.Fatalf("read obligation footprint: %v", err)
	}
	return footprint
}

func f2pPrepareCounts(t *testing.T, st *store.Store) (obligations, history, events int64) {
	t.Helper()
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM obligation),
		        (SELECT count(*) FROM obligation_history),
		        (SELECT count(*) FROM outbox WHERE event_type = $1)`,
		filing.EventType(filing.ActionObligationCreated)).
		Scan(&obligations, &history, &events); err != nil {
		t.Fatalf("read prepare counts: %v", err)
	}
	return obligations, history, events
}

func TestF2pPrepareReturnsCreatesMissingObligationsThroughDayAndIsIdempotent(t *testing.T) {
	t.Parallel()
	_, _, filingStore := openModuleStores(t)
	seedF2pPrepareView(t, filingStore, f2pWiringRegistration, f2pWiringTaxpayer, filing.ViewReady)
	c, pack := wiringPack(t)
	ports := newFilingPreparePort(filingStore, pack, c)
	horizonQuery := registration.FilingQuery{
		Taxpayer: f2pWiringTaxpayer, TIN: "000000777",
		TaxType: f2pWiringTaxType, Through: "2027-01-05",
	}
	horizon, err := ports.PrepareReturns(t.Context(), horizonQuery)
	if err != nil {
		t.Fatalf("PrepareReturns through horizon: %v", err)
	}
	if len(horizon) != 12 || horizon[0].PeriodStart != "2026-12-15" ||
		horizon[11].PeriodStart != "2027-11-01" {
		t.Fatalf("horizon prepared returns = %d first %s last %s, want 12 through 2027-11-01",
			len(horizon), horizon[0].PeriodStart, horizon[11].PeriodStart)
	}

	query := registration.FilingQuery{
		Taxpayer: f2pWiringTaxpayer, TIN: "000000777",
		TaxType: f2pWiringTaxType, Through: f2pWiringThrough,
	}
	created, err := ports.PrepareReturns(t.Context(), query)
	if err != nil {
		t.Fatalf("PrepareReturns: %v", err)
	}
	want := []registration.OutstandingReturn{
		{Obligation: filing.ObligationReference(f2pWiringRegistration, "vat_monthly", "2027-12-01"),
			PeriodStart: "2027-12-01", PeriodEnd: "2028-01-01", DueDate: "2028-01-20"},
		{Obligation: filing.ObligationReference(f2pWiringRegistration, "vat_monthly", "2028-01-01"),
			PeriodStart: "2028-01-01", PeriodEnd: "2028-02-01", DueDate: "2028-02-21"},
		{Obligation: filing.ObligationReference(f2pWiringRegistration, "vat_monthly", "2028-02-01"),
			PeriodStart: "2028-02-01", PeriodEnd: "2028-03-01", DueDate: "2028-03-20"},
	}
	if len(created) != len(want) {
		t.Fatalf("created returns = %+v, want %+v", created, want)
	}
	for i := range want {
		if created[i] != want[i] {
			t.Fatalf("created return %d = %+v, want %+v", i, created[i], want[i])
		}
	}
	obligations, history, events := f2pPrepareCounts(t, filingStore)
	if obligations != 15 || history != 15 || events != 15 {
		t.Fatalf("after prepare obligations=%d history=%d events=%d, want 15 each",
			obligations, history, events)
	}
	after := f2pObligationFootprint(t, filingStore)

	again, err := ports.PrepareReturns(t.Context(), query)
	if err != nil {
		t.Fatalf("repeat PrepareReturns: %v", err)
	}
	if again == nil || len(again) != 0 {
		t.Fatalf("repeat prepared returns = %#v, want empty non-nil", again)
	}
	obligations, history, events = f2pPrepareCounts(t, filingStore)
	if obligations != 15 || history != 15 || events != 15 {
		t.Fatalf("repeat prepare counts obligations=%d history=%d events=%d, want 15 each",
			obligations, history, events)
	}
	if got := f2pObligationFootprint(t, filingStore); got != after {
		t.Fatalf("repeat prepare changed obligations:\ngot=%s\nwant=%s", got, after)
	}
}

func TestF2pPrepareReturnsRefusesNotReadyViewsWithoutChanges(t *testing.T) {
	t.Parallel()
	_, _, filingStore := openModuleStores(t)
	seedF2pPrepareView(t, filingStore, "typereg-f2p-ready", f2pWiringTaxpayer, filing.ViewReady)
	seedF2pPrepareView(t, filingStore, "typereg-f2p-stale", f2pWiringTaxpayer, filing.ViewStale)
	c, pack := wiringPack(t)
	ports := newFilingPreparePort(filingStore, pack, c)
	query := registration.FilingQuery{
		Taxpayer: f2pWiringTaxpayer, TaxType: f2pWiringTaxType, Through: f2pWiringThrough,
	}
	before := f2pObligationFootprint(t, filingStore)

	_, err := ports.PrepareReturns(t.Context(), query)
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) ||
		conflict.Conflict().Reason != domain.ReasonRegistrationViewNotReady {
		t.Fatalf("stale view error = %v, want registration_view_not_ready", err)
	}
	obligations, history, events := f2pPrepareCounts(t, filingStore)
	if obligations != 0 || history != 0 || events != 0 {
		t.Fatalf("stale refusal wrote obligations=%d history=%d events=%d, want 0 each",
			obligations, history, events)
	}
	if got := f2pObligationFootprint(t, filingStore); got != before {
		t.Fatalf("stale refusal changed obligations: got=%s want=%s", got, before)
	}

	if _, err := filingStore.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-f2p-stale", filing.ViewBootstrapping); err != nil {
		t.Fatalf("mark view bootstrapping: %v", err)
	}
	if _, err := ports.PrepareReturns(t.Context(), query); !errors.As(err, &conflict) ||
		conflict.Conflict().Reason != domain.ReasonRegistrationViewNotReady {
		t.Fatalf("bootstrapping view error = %v, want registration_view_not_ready", err)
	}
	if got := f2pObligationFootprint(t, filingStore); got != before {
		t.Fatalf("bootstrapping refusal changed obligations: got=%s want=%s", got, before)
	}
}

func f2pPrepareError(ctx context.Context, ports *filingPreparePort,
	query registration.FilingQuery,
) error {
	_, err := ports.PrepareReturns(ctx, query)
	return err
}

func TestF2pPrepareReturnsPropagatesStoreAndQueryErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	valid := registration.FilingQuery{
		Taxpayer: f2pWiringTaxpayer, TaxType: f2pWiringTaxType, Through: f2pWiringThrough,
	}
	c, pack := wiringPack(t)
	if err := f2pPrepareError(ctx, nil, valid); err == nil {
		t.Fatal("nil prepare port returned nil error")
	}
	if err := f2pPrepareError(ctx, newFilingPreparePort(nil, pack, c), valid); err == nil {
		t.Fatal("prepare port without store returned nil error")
	}
	_, _, filingStore := openModuleStores(t)
	noPack := newFilingPreparePort(filingStore, nil, c)
	if err := f2pPrepareError(ctx, noPack, valid); err == nil {
		t.Fatal("prepare port without pack returned nil error")
	}
	ports := newFilingPreparePort(filingStore, pack, c)
	var conflict domain.ConflictError
	empty, err := ports.PrepareReturns(ctx, valid)
	if !errors.As(err, &conflict) ||
		conflict.Conflict().Reason != domain.ReasonRegistrationViewNotReady ||
		empty != nil {
		t.Fatalf("prepare without a view = %#v, %v; want registration_view_not_ready", empty, err)
	}
	for name, mutate := range map[string]func(*registration.FilingQuery){
		"missing taxpayer":       func(q *registration.FilingQuery) { q.Taxpayer = "" },
		"missing tax type":       func(q *registration.FilingQuery) { q.TaxType = "" },
		"invalid through":        func(q *registration.FilingQuery) { q.Through = "2028-02-30" },
		"invalid due date":       func(q *registration.FilingQuery) { q.DueDate = "2028-02-30" },
		"invalid period through": func(q *registration.FilingQuery) { q.PeriodThrough = "2028-02-30" },
	} {
		query := valid
		mutate(&query)
		if err := f2pPrepareError(ctx, ports, query); err == nil {
			t.Fatalf("%s query returned nil error, want refusal", name)
		}
	}
	filingStore.Close()
	if err := f2pPrepareError(ctx, ports, valid); err == nil {
		t.Fatal("prepare on closed store returned nil error")
	}
}
