package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func e3iLoadResumptionEvent(t *testing.T, st *store.Store, effectiveDate string) outbox.Event {
	t.Helper()
	var raw []byte
	err := st.QueryRow(t.Context(),
		`SELECT envelope FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'effective_date' = $2
		 ORDER BY id LIMIT 1`,
		outbox.EventType(outbox.ActionFilingResumption), effectiveDate).Scan(&raw)
	if err != nil {
		t.Fatalf("load filing resumption event: %v", err)
	}
	var event outbox.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("decode filing resumption event: %v", err)
	}
	return event
}

func e3iAppendResumption(t *testing.T, st *store.Store, registration, taxType, effectiveDate string) outbox.Event {
	t.Helper()
	return e3iAppendResumptionRevision(t, st, registration, taxType, effectiveDate, 1)
}

func e3iAppendResumptionRevision(t *testing.T, st *store.Store, registration, taxType, effectiveDate string,
	revision int) outbox.Event {
	t.Helper()
	event, err := outbox.AppendFilingResumption(t.Context(), st, outbox.ReinstatementNotice{
		Registration:     registration,
		Taxpayer:         "taxpayer-" + registration,
		TaxType:          taxType,
		RequestReference: "request-" + registration,
		EffectiveDate:    effectiveDate,
		Reason:           "verified",
		Actor:            "principal-checker-a",
		Office:           "A",
		RequestID:        "req-e3i-" + registration,
		Revision:         revision,
		Time:             fixedInstant,
	})
	if err != nil {
		t.Fatalf("append filing resumption event: %v", err)
	}
	return event
}

type e3iHistoricalEntry struct {
	taxType       string
	period        string
	effectiveDate string
	registration  string
	eventID       string
	appliedAt     time.Time
}

func e3iSeedHistoricalEntry(t *testing.T, st *store.Store, entry e3iHistoricalEntry) {
	t.Helper()
	periodStart := entry.period + "-01"
	execR7bSQL(t, &testServer{store: st},
		`INSERT INTO filing_schedule_projection
		 (tax_type, period, period_start, effective_date, registration, event_id, payload, applied_at)
		 VALUES ($1, $2, $3, $4, $5, $6, '{"historical":true}'::jsonb, $7)`,
		entry.taxType, entry.period, periodStart, entry.effectiveDate,
		entry.registration, entry.eventID, entry.appliedAt.UTC())
}

func TestE3iCase1SuspendedVATResumesInJulyWithoutTouchingJune(t *testing.T) {
	t.Parallel()
	const effective = "2026-07-01"
	at := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	fx := newE3dFixtureAt(t, at, "000000901", "Iris", "Ivy")
	e3dSuspendTarget(t, fx)
	statusReq := e3dProposeReactivation(t, fx, tokenMakerA, effective)
	rec := fx.s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, statusReq.Reference, "approve"),
		actionBody(t, 1, "verified"), "")
	assertStatus(t, rec, http.StatusOK)
	event := e3iLoadResumptionEvent(t, fx.s.store, effective)

	juneApplied := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	e3iSeedHistoricalEntry(t, fx.s.store, e3iHistoricalEntry{
		taxType: "vat", period: "2026-06", effectiveDate: "2026-06-01",
		registration: "typereg-historical-june", eventID: "historical-june",
		appliedAt: juneApplied,
	})
	juneBefore := scalarString(t, fx.s.store,
		`SELECT event_id || '|' || effective_date::text || '|' ||
		        to_char(applied_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS')
		 FROM filing_schedule_projection WHERE tax_type = 'vat' AND period = '2026-06'`)

	consumer := NewFilingResumptionConsumer(fx.s.store, clock.NewFixedClock(at))
	if err := consumer.Receive(t.Context(), outbound.DestinationFiling, event); err != nil {
		t.Fatalf("first filing resumption delivery: %v", err)
	}
	if err := consumer.Receive(t.Context(), outbound.DestinationFiling, event); err != nil {
		t.Fatalf("second filing resumption delivery: %v", err)
	}

	entries, err := consumer.Entries(t.Context(), "vat")
	if err != nil {
		t.Fatalf("list filing schedule entries: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("filing schedule entries = %+v, want June history and July resumption", entries)
	}
	june := entries[0]
	if june.Period != "2026-06" || june.EventID != "historical-june" ||
		june.Registration != "typereg-historical-june" {
		t.Fatalf("June historical entry changed: %+v", june)
	}
	juneAfter := scalarString(t, fx.s.store,
		`SELECT event_id || '|' || effective_date::text || '|' ||
		        to_char(applied_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS')
		 FROM filing_schedule_projection WHERE tax_type = 'vat' AND period = '2026-06'`)
	if juneAfter != juneBefore {
		t.Fatalf("June historical entry = %q, want unchanged %q", juneAfter, juneBefore)
	}
	july := entries[1]
	if july.TaxType != "vat" || july.Period != "2026-07" || july.PeriodStart != "2026-07-01" ||
		july.EffectiveDate != effective || july.Registration != fx.vat.Reference ||
		july.EventID != event.ID || !july.AppliedAt.Equal(at) {
		t.Fatalf("July resumption entry = %+v", july)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM filing_schedule_projection WHERE tax_type = 'vat' AND period = '2026-07'`); got != 1 {
		t.Fatalf("July entry count = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM filing_schedule_projection WHERE tax_type = 'vat' AND period < '2026-07'`); got != 1 {
		t.Fatalf("pre-July entry count = %d, want only the historical June entry", got)
	}
}

func TestE3iCase2ExistingJulyEntrySurvivesRestartWithoutDuplicate(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	event := e3iAppendResumption(t, s.store, "typereg-e3i-july", "vat", "2026-07-01")
	consumer := NewFilingResumptionConsumer(s.store, s.clock)
	if err := consumer.Receive(t.Context(), outbound.DestinationFiling, event); err != nil {
		t.Fatalf("first delivery: %v", err)
	}
	entries, err := consumer.Entries(t.Context(), "vat")
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries after first delivery = %+v, %v", entries, err)
	}
	first := entries[0]

	restarted := NewFilingResumptionConsumer(s.store, s.clock)
	if err := restarted.Receive(t.Context(), outbound.DestinationFiling, event); err != nil {
		t.Fatalf("restarted delivery: %v", err)
	}
	execR7bSQL(t, s,
		`DELETE FROM delivery_receiver_dedup WHERE receiver = $1 AND event_id = $2`,
		outbound.DestinationFiling, event.ID)
	if err := restarted.Receive(t.Context(), outbound.DestinationFiling, event); err != nil {
		t.Fatalf("projection-level replay after restart: %v", err)
	}

	entries, err = restarted.Entries(t.Context(), "vat")
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries after restart replay = %+v, %v", entries, err)
	}
	if entries[0] != first {
		t.Fatalf("July entry = %+v, want unchanged %+v", entries[0], first)
	}
	other := outbox.FilingResumption{
		EventID: "reinst-other-july", Subject: first.EventID, Registration: first.Registration,
		TaxType: "vat", EffectiveDate: "2026-07-20", RequestReference: "request-other", Time: fixedInstant,
	}
	outcome, err := applyFilingResumptionInTx(t, s.store, other)
	if err != nil || outcome != FilingResumptionDuplicate {
		t.Fatalf("same-period other event outcome = %q, %v", outcome, err)
	}
}

func applyFilingResumptionInTx(t *testing.T, st *store.Store, resumption outbox.FilingResumption) (FilingResumptionOutcome, error) {
	t.Helper()
	var outcome FilingResumptionOutcome
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var applyErr error
		outcome, applyErr = applyFilingResumption(ctx, tx, resumption, fixedInstant)
		return applyErr
	})
	return outcome, err
}

func TestE3iStaleInstructionRejectedWithoutAlteringProjection(t *testing.T) {
	t.Parallel()
	const registration = "typereg-e3i-stale"
	s := newTestServer(t)
	consumer := NewFilingResumptionConsumer(s.store, s.clock)
	july := e3iAppendResumption(t, s.store, registration, "vat", "2026-07-01")
	if err := consumer.Receive(t.Context(), outbound.DestinationFiling, july); err != nil {
		t.Fatalf("deliver July: %v", err)
	}
	before, err := consumer.Entries(t.Context(), "vat")
	if err != nil || len(before) != 1 {
		t.Fatalf("entries before stale delivery = %+v, %v", before, err)
	}

	june := e3iAppendResumptionRevision(t, s.store, registration, "vat", "2026-06-01", 2)
	err = consumer.Receive(t.Context(), outbound.DestinationFiling, june)
	if !errors.Is(err, ErrStaleFilingResumption) {
		t.Fatalf("June after July error = %v, want ErrStaleFilingResumption", err)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM delivery_receiver_dedup WHERE receiver = $1 AND event_id = $2`,
		outbound.DestinationFiling, june.ID); got != 0 {
		t.Fatalf("stale delivery dedup rows = %d, want 0", got)
	}
	after, err := consumer.Entries(t.Context(), "vat")
	if err != nil || len(after) != 1 || after[0] != before[0] {
		t.Fatalf("entries after stale delivery = %+v, %v, want unchanged %+v", after, err, before)
	}

	august := e3iAppendResumptionRevision(t, s.store, registration, "vat", "2026-08-01", 3)
	if err := consumer.Receive(t.Context(), outbound.DestinationFiling, august); err != nil {
		t.Fatalf("deliver August: %v", err)
	}
	may := e3iAppendResumptionRevision(t, s.store, registration, "vat", "2026-05-01", 4)
	if err := consumer.Receive(t.Context(), outbound.DestinationFiling, may); !errors.Is(err, ErrStaleFilingResumption) {
		t.Fatalf("May after August error = %v, want ErrStaleFilingResumption", err)
	}
	execR7bSQL(t, s,
		`DELETE FROM delivery_receiver_dedup WHERE receiver = $1 AND event_id = $2`,
		outbound.DestinationFiling, july.ID)
	if err := consumer.Receive(t.Context(), outbound.DestinationFiling, july); err != nil {
		t.Fatalf("replaying already-applied July after August: %v", err)
	}
	entries, err := consumer.Entries(t.Context(), "vat")
	if err != nil {
		t.Fatalf("list entries: %v", err)
	}
	if len(entries) != 2 || entries[0].Period != "2026-07" || entries[1].Period != "2026-08" {
		t.Fatalf("entries after stale and replay deliveries = %+v", entries)
	}
}

func TestE3iHistoricalPeriodsPreservedAcrossEventStreamReplay(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	consumer := NewFilingResumptionConsumer(s.store, s.clock)
	june := e3iAppendResumption(t, s.store, "typereg-e3i-replay", "vat", "2026-06-01")
	july := e3iAppendResumptionRevision(t, s.store, "typereg-e3i-replay", "vat", "2026-07-01", 2)
	for _, event := range []outbox.Event{june, july} {
		if err := consumer.Receive(t.Context(), outbound.DestinationFiling, event); err != nil {
			t.Fatalf("deliver %s: %v", event.Data.EffectiveDate, err)
		}
	}
	before, err := consumer.Entries(t.Context(), "vat")
	if err != nil || len(before) != 2 {
		t.Fatalf("entries before replay = %+v, %v", before, err)
	}
	if before[0].Period != "2026-06" || before[1].Period != "2026-07" {
		t.Fatalf("period order = %+v", before)
	}
	execR7bSQL(t, s, `DELETE FROM delivery_receiver_dedup WHERE receiver = $1`, outbound.DestinationFiling)

	replayed := NewFilingResumptionConsumer(s.store, s.clock)
	for _, event := range []outbox.Event{june, july} {
		if err := replayed.Receive(t.Context(), outbound.DestinationFiling, event); err != nil {
			t.Fatalf("replay %s: %v", event.Data.EffectiveDate, err)
		}
	}
	if err := replayed.Receive(t.Context(), outbound.DestinationFiling, june); err != nil {
		t.Fatalf("replay historical June after July: %v", err)
	}
	after, err := replayed.Entries(t.Context(), "vat")
	if err != nil || len(after) != 2 {
		t.Fatalf("entries after replay = %+v, %v", after, err)
	}
	for i := range before {
		if after[i] != before[i] {
			t.Fatalf("entry %d after replay = %+v, want unchanged %+v", i, after[i], before[i])
		}
	}
}

func TestE3iConcurrentAndRepeatedDeliveriesStayIdempotent(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	consumer := NewFilingResumptionConsumer(s.store, s.clock)
	event := e3iAppendResumption(t, s.store, "typereg-e3i-concurrent", "vat", "2026-07-01")

	const deliveries = 4
	start := make(chan struct{})
	errs := make(chan error, deliveries)
	var wg sync.WaitGroup
	for range deliveries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- consumer.Receive(t.Context(), outbound.DestinationFiling, event)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent delivery error = %v", err)
		}
	}
	entries, err := consumer.Entries(t.Context(), "vat")
	if err != nil || len(entries) != 1 || entries[0].Period != "2026-07" {
		t.Fatalf("entries after concurrent deliveries = %+v, %v", entries, err)
	}

	first := e3iAppendResumption(t, s.store, "typereg-e3i-race-a", "paye", "2026-07-01")
	second := e3iAppendResumptionRevision(t, s.store, "typereg-e3i-race-a", "paye", "2026-07-15", 2)
	start = make(chan struct{})
	raceErrs := make(chan error, 2)
	for _, item := range []outbox.Event{first, second} {
		wg.Add(1)
		go func(event outbox.Event) {
			defer wg.Done()
			<-start
			raceErrs <- consumer.Receive(t.Context(), outbound.DestinationFiling, event)
		}(item)
	}
	close(start)
	wg.Wait()
	close(raceErrs)
	for err := range raceErrs {
		if err != nil {
			t.Fatalf("same-period concurrent delivery error = %v", err)
		}
	}
	paye, err := consumer.Entries(t.Context(), "paye")
	if err != nil || len(paye) != 1 || paye[0].Period != "2026-07" {
		t.Fatalf("paye entries after same-period race = %+v, %v", paye, err)
	}
	all, err := consumer.Entries(t.Context(), "")
	if err != nil || len(all) != 2 {
		t.Fatalf("all entries = %+v, %v", all, err)
	}
}

func TestE3iProjectionHelpersAndInputValidation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	if period, start, err := filingSchedulePeriod("2026-07-01"); err != nil ||
		period != "2026-07" || start.Format("2006-01-02") != "2026-07-01" {
		t.Fatalf("filingSchedulePeriod = %q/%s/%v", period, start, err)
	}
	if _, _, err := filingSchedulePeriod("2026-7-1"); err == nil {
		t.Fatal("invalid effective date = nil error, want error")
	}
	if _, err := applyFilingResumption(ctx, nil, outbox.FilingResumption{}, fixedInstant); err == nil {
		t.Fatal("apply with nil transaction = nil error, want error")
	}

	s := newTestServer(t)
	consumer := NewFilingResumptionConsumer(s.store, s.clock)
	valid := e3iAppendResumption(t, s.store, "typereg-e3i-invalid", "vat", "2026-07-01")
	if err := consumer.Receive(ctx, "accounting", valid); err == nil {
		t.Fatal("wrong destination = nil error, want error")
	}
	broken := valid
	broken.Type = outbox.EventType(outbox.ActionCertificateReplacement)
	if err := consumer.Receive(ctx, outbound.DestinationFiling, broken); err == nil {
		t.Fatal("broken event = nil error, want error")
	}
	if err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := applyFilingResumption(ctx, tx, outbox.FilingResumption{}, fixedInstant); err == nil {
			t.Fatal("missing resumption fields = nil error, want error")
		}
		if _, err := applyFilingResumption(ctx, tx, outbox.FilingResumption{
			EventID: "e", Registration: "r", TaxType: "vat", EffectiveDate: "bad-day",
		}, fixedInstant); err == nil {
			t.Fatal("invalid resumption date = nil error, want error")
		}
		return nil
	}); err != nil {
		t.Fatalf("validation transaction: %v", err)
	}

	nilConsumer := NewFilingResumptionConsumer(nil, nil)
	if _, err := nilConsumer.Entries(ctx, "vat"); err == nil {
		t.Fatal("nil store entries = nil error, want error")
	}
	if err := nilConsumer.Receive(ctx, outbound.DestinationFiling, valid); err == nil {
		t.Fatal("nil store receive = nil error, want error")
	}
}
