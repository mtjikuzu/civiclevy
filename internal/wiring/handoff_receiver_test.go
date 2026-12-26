package wiring

import (
	"log/slog"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	simulated "github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
)

func TestRealAccountingRepublishesAcknowledgementThroughDispatcher(t *testing.T) {
	t.Parallel()
	_, registry, filingStore, ledger := openAccountingModuleStores(t)
	instant := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	c := &accountingMutableClock{at: instant}
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := accounting.LoadChart(t.Context(), ledger, pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	stores := deliveryModuleStores{filing: filingStore, accounting: ledger, accountingMode: "real"}
	dispatcher, err := buildEventDeliveryWithModules(registry, stores, c, func(string) string { return "" }, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	seedAccountingWiringHandoff(t, registry, filingStore, instant)
	appendAccountingHandoffEvent(t, filingStore, "first", 1, instant)
	assertAccountingDispatch(t, dispatcher, 1, 0)
	assertAccountingDispatch(t, dispatcher, 1, 0)
	assertFilingHandoffPosted(t, filingStore, 2)
	assertAccountingDispatch(t, dispatcher, 1, 0)

	c.Set(instant.Add(time.Hour))
	// Leave space for the Filing events emitted by the first acknowledgement.
	appendAccountingHandoffEvent(t, filingStore, "retry", 100, c.Now())
	assertAccountingDispatch(t, dispatcher, 1, 0)
	assertAccountingDispatch(t, dispatcher, 1, 0)
	assertFilingHandoffPosted(t, filingStore, 2)
	assertAssessmentNoticeOnce(t, filingStore, registry)
	assertAccountingJournalRows(t, ledger, 0)
	assertAccountingOutboxRows(t, ledger, simulated.ActionLiabilityHandoffAcknowledged, 2)
	var ok bool
	err = ledger.QueryRow(t.Context(), `SELECT count(DISTINCT o.data)=1 AND count(*)=2
		AND (SELECT count(*) FROM ledger_journal)=1
		FROM outbox o JOIN ledger_journal j ON o.data->>'journal_reference'=j.journal_reference
		WHERE subject=$1 AND data->'business_references'=jsonb_build_array($2::text)
		AND (data->>'acknowledged_at')::timestamptz=$3`, wiringHandoffReference, wiringPostReference, instant).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("original acknowledgement and single journal = %t, %v", ok, err)
	}
}
