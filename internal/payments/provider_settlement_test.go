package payments_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/payments"
)

type settlementReport []payments.StatementLine

func (report settlementReport) BookedLines(_ context.Context, account string, after int64) ([]payments.StatementLine, error) {
	if account != "collections" || after != 0 {
		return nil, nil
	}
	return report, nil
}

func TestProviderSettlementSeparatesLateAndConflictingCredits(t *testing.T) {
	t.Parallel()
	f := newProviderCallbackFixture(t)
	f.pack.Payments.Channels = f.pack.Payments.Channels[:1]
	f.pack.Payments.Channels[0].SettlementDays = 1
	for _, entry := range []string{"SETTLED", "CONFLICT", "ABSENT"} {
		body := strings.Replace(pcBody, "TXN-1001", entry, 1)
		rec := f.post(t, providerCallbackRequest(t, pcCallbackURL, body, f.now, pcSecret, ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("callback = %d %s", rec.Code, rec.Body)
		}
	}
	c := clock.NewFixedClock(f.now.AddDate(0, 0, 2))
	jobs, err := payments.NewJobService(t.Context(), f.store, c)
	if err != nil {
		t.Fatal(err)
	}
	const day = "2026-12-16"
	report := settlementReport{
		{ID: 1, EntryReference: "SETTLED", AmountMinor: 12525, ValueOn: day},
		{ID: 2, EntryReference: "CONFLICT", AmountMinor: 12526, ValueOn: day},
		{ID: 3, EntryReference: "LATE", AmountMinor: 100, ValueOn: day},
		{ID: 4, EntryReference: "OLD", AmountMinor: 100, ValueOn: "2025-12-31"},
	}
	if err := jobs.ConfigureBankLines(f.pack, report); err != nil {
		t.Fatal(err)
	}
	if err := jobs.BankLines.RunDaily(t.Context(), "daily"); err != nil {
		t.Fatal(err)
	}
	watch := payments.ProviderSettlementWatch{Store: f.store, Pack: f.pack, Clock: c}
	if err := watch.RunDaily(t.Context(), "daily"); err != nil {
		t.Fatal(err)
	}
	assertSettlementOutcomes(t, f.store)
}

func assertSettlementOutcomes(t *testing.T, st *payments.Store) {
	t.Helper()
	var matched, conflicts, inactive, paid, alerted int
	err := st.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE outcome='matched' AND entry_reference IN ('SETTLED','LATE')),
		count(*) FILTER (WHERE reason='payment_reference_conflict' AND entry_reference='CONFLICT'),
		count(*) FILTER (WHERE reason='channel_not_allowed' AND entry_reference='OLD'),
		(SELECT count(*) FROM payments.payment),
		(SELECT count(*) FROM core.history_record WHERE action='provider_settlement_alert_raised'
			AND metadata->>'provider_reference' IN ('CONFLICT','ABSENT'))
		FROM payments.bank_line`).Scan(&matched, &conflicts, &inactive, &paid, &alerted)
	if err != nil || matched != 2 || conflicts != 1 || inactive != 1 || paid != 4 || alerted != 2 {
		t.Fatalf("matched=%d conflicts=%d inactive=%d paid=%d alerted=%d, %v", matched, conflicts, inactive, paid, alerted, err)
	}
}
