package wiring

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	simulated "github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func realHandoffDispatcher(t *testing.T, stores *Stores, c clock.Clock) *delivery.Dispatcher {
	t.Helper()
	modules := deliveryModuleStores{filing: stores.Filing, accounting: stores.Accounting}
	d, err := buildEventDeliveryWithModules(stores.Registry, modules, c, func(string) string { return "" }, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func finishHandoffImport(t *testing.T, stores *Stores, pack *countrypack.Pack, c clock.Clock) {
	t.Helper()
	run, err := RunAccountingImport(t.Context(), stores, pack, c)
	if err != nil || run.State != "finished" {
		t.Fatalf("final import = %+v, %v", run, err)
	}
}

func TestRealHandoffWaitsForImportThenDispatcherRetriesOnce(t *testing.T) {
	t.Parallel()
	_, registry, filing, ledger := openAccountingModuleStores(t)
	c := &accountingMutableClock{at: accountingHandoffRequest(t).FiledAt}
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := accounting.LoadChart(t.Context(), ledger, pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	stores := &Stores{Registry: registry, Filing: filing, Accounting: ledger}
	stores.SetAccountingMode(AccountingModeReal)
	h := NewHTTPServer(c, stores, nil, nil, nil).Handler
	assertCutoverReadiness(t, h, AccountingModeReal, "pending", "0")
	d := realHandoffDispatcher(t, stores, c)
	seedAccountingWiringHandoff(t, registry, filing, c.Now())
	event := appendAccountingHandoffEvent(t, filing, "in-flight", 1, c.Now())
	assertAccountingDispatch(t, d, 0, 1)
	assertAccountingDelivery(t, d, event.ID, delivery.StatePending, 1, "unavailable")
	if countRows(t, filing, `SELECT count(*) FROM liability_handoff WHERE state='requested' AND revision=1`) != 1 {
		t.Fatal("delivery changed the requested handoff")
	}
	if n := countRows(t, ledger, `SELECT count(*) FROM outbox`); n != 0 {
		t.Fatalf("published %d replies before import", n)
	}

	d = dispatchDuringImport(t, stores, pack, c, event.ID)
	policy := delivery.DefaultConfig()
	finishHandoffImport(t, stores, pack, c)
	assertCutoverReadiness(t, h, AccountingModeReal, "finished", "0")
	c.Set(c.Now().Add(policy.RetryDelay(policy.MaxAttempts)))
	assertAccountingDispatch(t, d, 1, 0)
	assertAccountingDelivery(t, d, event.ID, delivery.StateAcknowledged, policy.MaxAttempts+1, "")
	assertAccountingDispatch(t, d, 1, 0)
	assertFilingHandoffPosted(t, filing, 2)
	assertAccountingOutboxRows(t, ledger, simulated.ActionLiabilityHandoffAcknowledged, 1)
	assertAccountingOutboxRows(t, ledger, simulated.ActionLiabilityHandoffRefused, 0)
}

// Start real mode while another worker holds the import lease. Stop the
// worker after the first retry and resume the same job to run its check.
func dispatchDuringImport(t *testing.T, stores *Stores, pack *countrypack.Pack, c *accountingMutableClock, eventID string) *delivery.Dispatcher {
	t.Helper()
	ctx := t.Context()
	// Advance only the dispatcher clock while the import holds its lease.
	w, err := accounting.NewJobWorker(ctx, stores.Accounting, clock.NewFixedClock(c.Now()))
	if err != nil {
		t.Fatal(err)
	}
	run, err := w.Start(ctx, "import", "2027-01-05", pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	var d *delivery.Dispatcher
	policy := delivery.DefaultConfig()
	err = w.Run(ctx, run.Kind, run.ID, func(ctx context.Context, _ pgx.Tx, _ accounting.JobRun) (string, error) {
		env := fullEnvironment(t)
		svc, err := BuildContext(ctx, stores.Registry, pack, c, func(key string) string { return env[key] },
			slog.New(slog.DiscardHandler), WithFilingStore(stores.Filing), WithAccountingStore(stores.Accounting), WithAccountingMode(AccountingModeReal))
		if err != nil {
			return "", err
		}
		d = svc.Dispatcher
		details, err := stores.ReadinessDetails(ctx)
		if err != nil || details["accounting_import_state"] != "running" || details["accounting_handoffs_imported"] != "0" {
			t.Fatalf("active import readiness = %v, %v", details, err)
		}
		c.Set(c.Now().Add(policy.RetryDelay(1)))
		result, err := d.DispatchDue(ctx)
		if err != nil || result.Failed != 1 || len(result.Deliveries) != 1 || result.Deliveries[0].EventID != eventID {
			t.Fatalf("dispatch during active import = %+v, %v", result, err)
		}
		return "", accounting.ErrStopJob
	})
	if !errors.Is(err, accounting.ErrStopJob) {
		t.Fatalf("pause import = %v", err)
	}
	assertAccountingDelivery(t, d, eventID, delivery.StatePending, 2, "unavailable")
	assertCutoverReadiness(t, NewHTTPServer(c, stores, nil, nil, nil).Handler, AccountingModeReal, "stopped", "0")
	for attempt := 3; attempt <= policy.MaxAttempts; attempt++ {
		c.Set(c.Now().Add(policy.RetryDelay(attempt - 1)))
		assertAccountingDispatch(t, d, 0, 1)
		assertAccountingDelivery(t, d, eventID, delivery.StatePending, attempt, "unavailable")
	}
	return d
}

func TestSupervisorRetriesSimulatedRefusalAfterRealSwitch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeAccountingFixture(t, dir, "refuse.json", []byte(`{"`+wiringPostReference+`":"account_closed"}`))
	c := clock.NewFixedClock(accountingHandoffRequest(t).FiledAt)
	registry, filing, ledger, sender := newAccountingDispatcher(t, dir, c)
	seedAccountingWiringHandoff(t, registry, filing, c.Now())
	event := appendAccountingHandoffEvent(t, filing, "before-switch", 1, c.Now())
	assertFixtureRefusal(t, sender, ledger, event.ID)
	assertFilingHandoffRefused(t, sender, filing)

	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	env := fullEnvironment(t)
	env["CIVICLEVY_ACCOUNTING_DIR"] = dir
	services, err := BuildContext(t.Context(), registry, pack, c, func(key string) string { return env[key] },
		slog.New(slog.DiscardHandler), WithFilingStore(filing), WithAccountingStore(ledger), WithAccountingMode(AccountingModeReal))
	if err != nil {
		t.Fatal(err)
	}
	assertSupervisorRetry(t, filing, pack, c)
	assertAccountingDispatch(t, services.Dispatcher, 1, 0)
	assertAccountingDispatch(t, services.Dispatcher, 1, 0)
	assertFilingHandoffPosted(t, filing, 4)
	assertAccountingJournalRows(t, ledger, 0)
	assertAccountingOutboxRows(t, ledger, simulated.ActionLiabilityHandoffAcknowledged, 1)
	if n := countRows(t, ledger, "SELECT count(*) FROM ledger_journal"); n != 1 {
		t.Fatalf("real journal rows = %d", n)
	}
}
