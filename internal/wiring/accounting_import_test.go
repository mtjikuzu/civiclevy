package wiring

import (
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	simulated "github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
)

func TestAccountingImportRetainsSimulatedReferenceOnRedelivery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := &accountingMutableClock{at: time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)}
	registry, filing, ledger, sender := newAccountingDispatcher(t, t.TempDir(), c)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := accounting.LoadChart(ctx, ledger, pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	seedAccountingWiringHandoff(t, registry, filing, c.Now())
	appendAccountingHandoffEvent(t, filing, "liability-handoff-requested:"+wiringHandoffReference, 1, c.Now())
	assertAccountingDispatch(t, sender, 1, 0)
	assertAccountingOutboxRows(t, ledger, simulated.ActionLiabilityHandoffAcknowledged, 1)

	// The simulation committed, but Filing has yet to receive the reply.
	stores := &Stores{Filing: filing, Accounting: ledger}
	c.Set(c.Now().Add(time.Hour))
	run, err := RunAccountingImport(ctx, stores, pack, c)
	if err != nil || run.Processed != 1 || run.Checkpoint != wiringHandoffReference {
		t.Fatalf("import = %+v, %v", run, err)
	}
	if got := countRows(t, ledger, "SELECT count(*) FROM outbox"); got != 1 {
		t.Fatalf("import published additional events, outbox size = %d", got)
	}
	assertAccountingDispatch(t, sender, 1, 0)
	assertFilingHandoffPosted(t, filing, 2)
	assertAccountingDispatch(t, sender, 1, 0)

	modules := deliveryModuleStores{filing: filing, accounting: ledger, accountingMode: AccountingModeReal}
	receiver, err := buildEventDeliveryWithModules(registry, modules, c, func(string) string { return "" }, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	appendAccountingHandoffEvent(t, filing, "redelivery", 100, c.Now())
	assertAccountingDispatch(t, receiver, 1, 0)
	assertAccountingDispatch(t, receiver, 1, 0)
	assertFilingHandoffPosted(t, filing, 2)
	assertAccountingOutboxRows(t, ledger, simulated.ActionLiabilityHandoffAcknowledged, 2)
	var ok bool
	err = ledger.QueryRow(ctx, `SELECT (SELECT count(*) FROM ledger_journal)=1
		AND count(*)=2 FROM outbox o JOIN handoff_acknowledgement a ON a.handoff_reference=o.subject
		JOIN ledger_journal j ON j.journal_reference=a.journal_reference
		WHERE o.data->>'journal_reference'=a.journal_reference`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("original journal and both replies agree = %t, %v", ok, err)
	}
}

func TestAccountingImportRejectsMissingDependencies(t *testing.T) {
	t.Parallel()
	if _, err := RunAccountingImport(t.Context(), nil, nil, nil); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing stores = %v", err)
	}
	c, pack := wiringPack(t)
	pack.Accounting.PostingRules = nil
	stores := &Stores{Accounting: &accounting.Store{}, Filing: &accounting.Store{}}
	if _, err := RunAccountingImport(t.Context(), stores, pack, c); err == nil {
		t.Fatal("import accepted a pack without posting rules")
	}
}

func TestRealAccountingStartRefusesImportMismatch(t *testing.T) {
	t.Parallel()
	_, _, filing, ledger := openAccountingModuleStores(t)
	_, pack := wiringPack(t)
	_, err := ledger.Exec(t.Context(), `INSERT INTO import_progress (state,mismatch_business_reference)
		VALUES ('import_mismatch','RET-BAD')`)
	if err != nil {
		t.Fatal(err)
	}
	config := buildOptions{filingStore: filing, accountingStore: ledger, accountingMode: AccountingModeReal}
	if err := prepareModuleStores(t.Context(), config, pack); !errors.Is(err, accounting.ErrImportMismatch) {
		t.Fatalf("real mode start = %v", err)
	}
}
