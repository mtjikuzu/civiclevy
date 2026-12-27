package wiring

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	ledger "github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	noticeFiled = "2026-02-16"
	noticeDue   = "2026-02-04"
)

func applyNoticeHandoff(t *testing.T, st *store.Store, intake ledger.HandoffIntake,
	service *ledger.Service, request acctest.Payload,
) ledger.HandoffResult {
	t.Helper()
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	var result ledger.HandoffResult
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var applyErr error
		result, applyErr = intake.Apply(ctx, tx, raw, service.PostAssessment)
		return applyErr
	})
	if err != nil || result.Refusal != "" || result.JournalID == 0 {
		t.Fatalf("handoff %s = %+v, %v", request["handoff_reference"], result, err)
	}
	return result
}

func assertNoticeDispatch(t *testing.T, dispatcher *delivery.Dispatcher) {
	t.Helper()
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("DispatchDue = %+v, %v", result, err)
	}
}

func assertOwnerNotice(t *testing.T, st *store.Store, family string, wants ...string) {
	t.Helper()
	var count int
	var body string
	err := st.QueryRow(t.Context(), `SELECT count(*), coalesce(min(body),'')
		FROM owner_notice WHERE family=$1 AND recipient='principal-owner' AND channel='portal'`, family).Scan(&count, &body)
	if err != nil || count != 1 {
		t.Fatalf("%s owner notices = %d, %v", family, count, err)
	}
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("%s notice body %q missing %q", family, body, want)
		}
	}
}

func TestLateFilingAndInterestChargesNotifyOwnerAndReversalCorrects(t *testing.T) {
	t.Parallel()
	_, registry, _, accountingStore := openAccountingModuleStores(t)
	f := acctest.New(t)
	c, pack := f.Clock, f.Pack
	instant := c.Now()
	if err := ledger.LoadChart(t.Context(), accountingStore, pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	seedAccountingOwner(t, registry, instant)
	dispatcher, err := buildEventDeliveryWithModules(registry,
		deliveryModuleStores{accounting: accountingStore, accountingMode: AccountingModeReal},
		c, func(string) string { return "" }, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	service, err := accountingMovements(accountingStore, c, pack, true)
	if err != nil {
		t.Fatal(err)
	}
	intake := ledger.HandoffIntake{Pack: pack, Clock: c}
	first := f.Handoff(wiringReturnReference, 200000)
	first["due_date"], first["statutory_due_date"] = noticeDue, noticeDue
	first["lateness"] = ledger.LiabilityHandoffLateness{DaysLate: 12, LateFilingsInLookback: 1}
	applyNoticeHandoff(t, accountingStore, intake, service, first)
	assertNoticeDispatch(t, dispatcher)

	var liability string
	if err := accountingStore.QueryRow(t.Context(),
		`SELECT liability_reference FROM liability`).Scan(&liability); err != nil {
		t.Fatal(err)
	}
	penalty := []string{liability, "LFPEN", "late filing", "100.00", "2026-02-05", noticeFiled}
	assertOwnerNotice(t, registry, countrypack.NoticePenalty, penalty...)
	if !applyNoticeHandoff(t, accountingStore, intake, service, first).Replayed {
		t.Fatal("second handoff was not a replay")
	}
	assertNoticeDispatch(t, dispatcher)
	assertOwnerNotice(t, registry, countrypack.NoticePenalty, penalty...)

	var interestEntry int64
	err = accountingStore.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var postErr error
		interestEntry, postErr = service.BringInterestUpToDate(ctx, tx, pack, liability,
			noticeFiled, instant, 0)
		return postErr
	})
	if err != nil || interestEntry == 0 {
		t.Fatalf("bring interest up to date = %d, %v", interestEntry, err)
	}
	assertNoticeDispatch(t, dispatcher)
	assertOwnerNotice(t, registry, countrypack.NoticeInterest, liability, "INTRES", "8.55", noticeDue, noticeFiled)

	cancel := maps.Clone(first)
	cancel["handoff_reference"], cancel["cause"] = "HND-NOTICE-CANCEL", "cancel"
	cancel["entries"] = []acctest.Payload{{
		"business_reference": wiringReturnReference + "/v1/reverse/1", "kind": "reverse", "version_no": 1,
		"reverses": wiringPostReference, "amount": "2000.00", "currency": pack.Currency,
	}}
	applyNoticeHandoff(t, accountingStore, intake, service, cancel)
	assertNoticeDispatch(t, dispatcher)
	assertOwnerNotice(t, registry, countrypack.NoticePenaltyCorrection, penalty...)
	assertOwnerNotice(t, registry, countrypack.NoticePenalty, penalty...)
}
