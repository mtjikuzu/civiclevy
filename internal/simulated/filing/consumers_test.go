package filing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestF0mYearEndConsumerRecordsOnceAcrossRedelivery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.New(t)
	instant := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	event, err := outbox.AppendYearEndChange(ctx, st, outbox.YearEndChangeNotice{
		Amendment:        "app-f0m-yearend",
		Party:            "party-f0m-yearend",
		Taxpayer:         "taxpayer-f0m-yearend",
		PreviousYearEnd:  "02-28",
		NewYearEnd:       "12-31",
		TaxpayerRevision: 2,
		Time:             instant,
	})
	if err != nil {
		t.Fatalf("append year end event: %v", err)
	}
	consumer := NewYearEndConsumer(st, clock.NewFixedClock(instant))
	for attempt := range 2 {
		if err := consumer.Receive(ctx, outbound.DestinationFiling, event); err != nil {
			t.Fatalf("delivery %d: %v", attempt, err)
		}
	}
	if _, err := st.Exec(ctx,
		`DELETE FROM delivery_receiver_dedup WHERE receiver = $1 AND event_id = $2`,
		outbound.DestinationFiling, event.ID); err != nil {
		t.Fatalf("clear receiver dedup: %v", err)
	}
	if err := consumer.Receive(ctx, outbound.DestinationFiling, event); err != nil {
		t.Fatalf("instruction-level replay: %v", err)
	}
	instructions, err := consumer.Instructions(ctx)
	if err != nil {
		t.Fatalf("list instructions: %v", err)
	}
	if len(instructions) != 1 {
		t.Fatalf("instructions = %+v, want exactly 1", instructions)
	}
	got := instructions[0]
	if got.Reference != "app-f0m-yearend-filing-stub-period" || got.EventID != event.ID ||
		got.Amendment != event.Data.RequestReference || got.Taxpayer != event.Data.TaxpayerReference ||
		got.PreviousYearEnd != "02-28" || got.NewYearEnd != "12-31" ||
		got.TaxpayerRevision != 2 || got.Instruction != YearEndInstructionStub ||
		!got.CreatedAt.Equal(instant) {
		t.Fatalf("year end instruction = %+v", got)
	}
	var count int
	if err := st.QueryRow(ctx,
		`SELECT count(*) FROM year_end_filing_instruction WHERE event_id = $1`, event.ID).Scan(&count); err != nil {
		t.Fatalf("count stored instructions: %v", err)
	}
	if count != 1 {
		t.Fatalf("stored instructions = %d, want 1", count)
	}
}

func TestF0mYearEndInstructionValidation(t *testing.T) {
	t.Parallel()
	if err := recordYearEndFilingInstruction(t.Context(), nil, YearEndInstruction{}); err == nil {
		t.Fatal("nil transaction error = nil, want error")
	}
	st := storetest.New(t)
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordYearEndFilingInstruction(ctx, tx, YearEndInstruction{}); err == nil {
			t.Fatal("missing fields error = nil, want error")
		}
		if err := recordYearEndFilingInstruction(ctx, tx, YearEndInstruction{
			Reference: "r", EventID: "evt-f0m", Amendment: "a", Taxpayer: "t",
			PreviousYearEnd: "02-28", NewYearEnd: "12-31", TaxpayerRevision: 2, Instruction: "pause",
		}); err == nil {
			t.Fatal("invalid instruction error = nil, want error")
		}
		return nil
	}); err != nil {
		t.Fatalf("validation transaction: %v", err)
	}
	consumer := NewYearEndConsumer(nil, clock.NewFixedClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)))
	if _, err := consumer.Instructions(t.Context()); err == nil {
		t.Fatal("nil store instructions error = nil, want error")
	}
}

func TestF0mResumptionConsumerRecordsOnceAndRejectsStaleWithoutChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.New(t)
	instant := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	event, err := outbox.AppendFilingResumption(ctx, st, outbox.ReinstatementNotice{
		Registration:     "typereg-f0m-resumption",
		Taxpayer:         "taxpayer-f0m-resumption",
		TaxType:          "vat",
		RequestReference: "request-f0m-resumption",
		EffectiveDate:    "2026-07-01",
		Reason:           "verified",
		Actor:            "principal-checker-a",
		Office:           "A",
		RequestID:        "req-f0m-resumption",
		Revision:         1,
		Time:             instant,
	})
	if err != nil {
		t.Fatalf("append resumption event: %v", err)
	}
	consumer := NewResumptionConsumer(st, clock.NewFixedClock(instant))
	for attempt := range 2 {
		if err := consumer.Receive(ctx, outbound.DestinationFiling, event); err != nil {
			t.Fatalf("delivery %d: %v", attempt, err)
		}
	}
	if _, err := st.Exec(ctx,
		`DELETE FROM delivery_receiver_dedup WHERE receiver = $1 AND event_id = $2`,
		outbound.DestinationFiling, event.ID); err != nil {
		t.Fatalf("clear receiver dedup: %v", err)
	}
	if err := consumer.Receive(ctx, outbound.DestinationFiling, event); err != nil {
		t.Fatalf("projection-level replay: %v", err)
	}
	entries, err := consumer.Entries(ctx, "vat")
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %+v, %v; want exactly 1", entries, err)
	}
	got := entries[0]
	if got.TaxType != "vat" || got.Period != "2026-07" || got.PeriodStart != "2026-07-01" ||
		got.EffectiveDate != "2026-07-01" || got.Registration != "typereg-f0m-resumption" ||
		got.EventID != event.ID || !got.AppliedAt.Equal(instant) {
		t.Fatalf("schedule entry = %+v", got)
	}
	before := got

	stale := event
	stale.ID = "reinst-f0m-stale"
	stale.Data.EffectiveDate = "2026-06-01"
	stale.Data.Revision = 2
	if err := consumer.Receive(ctx, outbound.DestinationFiling, stale); !errors.Is(err, ErrStaleFilingResumption) {
		t.Fatalf("stale resumption error = %v, want ErrStaleFilingResumption", err)
	}
	after, err := consumer.Entries(ctx, "vat")
	if err != nil || len(after) != 1 || after[0] != before {
		t.Fatalf("entries after stale = %+v, %v; want unchanged %+v", after, err, before)
	}
	var count int
	if err := st.QueryRow(ctx, `SELECT count(*) FROM filing_schedule_projection`).Scan(&count); err != nil {
		t.Fatalf("count schedule entries: %v", err)
	}
	if count != 1 {
		t.Fatalf("schedule entries = %d, want 1", count)
	}
}

func TestF0mResumptionValidationAndOutcomes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	if period, start, err := filingSchedulePeriod("2026-07-01"); err != nil ||
		period != "2026-07" || start.Format("2006-01-02") != "2026-07-01" {
		t.Fatalf("filingSchedulePeriod = %q/%s/%v", period, start, err)
	}
	if _, _, err := filingSchedulePeriod("2026-7-1"); err == nil {
		t.Fatal("invalid effective date = nil error, want error")
	}
	instant := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	if _, err := applyFilingResumption(ctx, nil, outbox.FilingResumption{}, instant); err == nil {
		t.Fatal("nil transaction error = nil, want error")
	}
	st := storetest.New(t)
	if err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := applyFilingResumption(ctx, tx, outbox.FilingResumption{}, instant); err == nil {
			t.Fatal("missing fields error = nil, want error")
		}
		if _, err := applyFilingResumption(ctx, tx, outbox.FilingResumption{
			EventID: "e", Registration: "r", TaxType: "vat", EffectiveDate: "bad-day",
		}, instant); err == nil {
			t.Fatal("invalid date error = nil, want error")
		}
		return nil
	}); err != nil {
		t.Fatalf("validation transaction: %v", err)
	}
	var applied, duplicate ResumptionOutcome
	if err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		applied, err = applyFilingResumption(ctx, tx, outbox.FilingResumption{
			EventID: "reinst-f0m-a", Registration: "typereg-f0m-outcomes", TaxType: "vat",
			EffectiveDate: "2026-07-01",
		}, instant)
		return err
	}); err != nil || applied != ResumptionApplied {
		t.Fatalf("first apply = %q, %v; want applied", applied, err)
	}
	if err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		duplicate, err = applyFilingResumption(ctx, tx, outbox.FilingResumption{
			EventID: "reinst-f0m-b", Registration: "typereg-f0m-outcomes", TaxType: "vat",
			EffectiveDate: "2026-07-20",
		}, instant)
		return err
	}); err != nil || duplicate != ResumptionDuplicate {
		t.Fatalf("same-period apply = %q, %v; want duplicate", duplicate, err)
	}
	nilConsumer := NewResumptionConsumer(nil, nil)
	if _, err := nilConsumer.Entries(ctx, "vat"); err == nil {
		t.Fatal("nil store entries error = nil, want error")
	}
}

func TestF0mRegistrationStartConsumerRecordsOnceAcrossRedelivery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.New(t)
	approvedAt := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	event, err := outbox.AppendFilingRegistrationStart(ctx, st, outbox.FilingRegistrationStartNotice{
		Application: "app-f0m-start", Registration: "typereg-f0m-start",
		Taxpayer: "taxpayer-f0m-start", TaxType: "vat", EffectiveDate: "2026-04-01",
		Source: "evidenced_turnover", TIN: "000000002", Actor: "principal-supervisor-a",
		Office: "A", RequestID: "req-f0m-start", Time: approvedAt,
	})
	if err != nil {
		t.Fatalf("append registration start: %v", err)
	}
	consumer := NewRegistrationConsumer(st, clock.NewFixedClock(approvedAt))
	for attempt := range 2 {
		if err := consumer.Receive(ctx, outbound.DestinationFiling, event); err != nil {
			t.Fatalf("delivery %d: %v", attempt, err)
		}
	}
	if _, err := st.Exec(ctx,
		`DELETE FROM delivery_receiver_dedup WHERE receiver = $1 AND event_id = $2`,
		outbound.DestinationFiling, event.ID); err != nil {
		t.Fatalf("clear receiver dedup: %v", err)
	}
	if err := consumer.Receive(ctx, outbound.DestinationFiling, event); err != nil {
		t.Fatalf("instruction-level replay: %v", err)
	}
	instructions, err := consumer.Instructions(ctx)
	if err != nil || len(instructions) != 1 {
		t.Fatalf("instructions = %+v, %v; want exactly 1", instructions, err)
	}
	instruction := instructions[0]
	if instruction.Reference != "typereg-f0m-start-filing-start" || instruction.EventID != event.ID ||
		instruction.Registration != "typereg-f0m-start" || instruction.Taxpayer != "taxpayer-f0m-start" ||
		instruction.TaxType != "vat" || instruction.EffectiveDate != "2026-04-01" ||
		instruction.TIN != "000000002" || !instruction.AppliedAt.Equal(approvedAt) {
		t.Fatalf("registration instruction = %+v", instruction)
	}
	periods, err := consumer.BackPeriods(ctx, "typereg-f0m-start")
	if err != nil || len(periods) != 3 {
		t.Fatalf("back periods = %+v, %v; want April, May and June", periods, err)
	}
	if periods[0].Period != "2026-04" || periods[0].PeriodStart != "2026-04-01" ||
		periods[0].PeriodEnd != "2026-04-30" || periods[0].EffectiveDate != "2026-04-01" ||
		periods[0].TIN != "000000002" || periods[2].Period != "2026-06" {
		t.Fatalf("back periods = %+v", periods)
	}
	var starts, backs int
	if err := st.QueryRow(ctx, `SELECT count(*) FROM filing_registration_start`).Scan(&starts); err != nil {
		t.Fatalf("count starts: %v", err)
	}
	if err := st.QueryRow(ctx, `SELECT count(*) FROM filing_back_period`).Scan(&backs); err != nil {
		t.Fatalf("count back periods: %v", err)
	}
	if starts != 1 || backs != 3 {
		t.Fatalf("stored starts/back periods = %d/%d, want 1/3", starts, backs)
	}
}

func TestF0mRegistrationStartValidationAndIncomeStart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	if err := recordRegistrationInstruction(ctx, nil, RegistrationInstruction{}); err == nil {
		t.Fatal("nil transaction error = nil, want error")
	}
	start := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	instruction := RegistrationInstruction{
		Reference: "ref", EventID: "evt-f0m-start", Registration: "typereg-f0m-helper",
		Taxpayer: "taxpayer-f0m-helper", TaxType: "vat", EffectiveDate: "2026-04-01", TIN: "12345678",
	}
	if _, err := backPeriodsForStart(instruction, start); err == nil {
		t.Fatal("missing applied time error = nil, want error")
	}
	instruction.AppliedAt = time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)
	if _, err := backPeriodsForStart(instruction, start); err == nil {
		t.Fatal("applied before effective error = nil, want error")
	}
	instruction.AppliedAt = time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC)
	instruction.TIN = ""
	if _, err := backPeriodsForStart(instruction, start); err != nil {
		t.Fatalf("valid back period input = %v", err)
	}
	st := storetest.New(t)
	for i, tc := range []RegistrationInstruction{
		{Reference: "ref"},
		{Reference: "ref", EventID: "evt", Registration: "r", Taxpayer: "t", TaxType: "vat", EffectiveDate: "bad-date"},
		{Reference: "ref", EventID: "evt", Registration: "r", Taxpayer: "t", TaxType: "vat", EffectiveDate: "2026-04-01"},
		{Reference: "ref", EventID: "evt", Registration: "r", Taxpayer: "t", TaxType: "vat", EffectiveDate: "2026-04-01", AppliedAt: time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)},
	} {
		err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return recordRegistrationInstruction(ctx, tx, tc)
		})
		if err == nil {
			t.Fatalf("invalid instruction %d error = nil, want error", i)
		}
	}
	var count int
	if err := st.QueryRow(ctx, `SELECT count(*) FROM filing_registration_start`).Scan(&count); err != nil {
		t.Fatalf("count starts after refusals: %v", err)
	}
	if count != 0 {
		t.Fatalf("starts after refusals = %d, want 0", count)
	}
	income := RegistrationInstruction{
		Reference: "typereg-f0m-income-filing-start", EventID: "evt-f0m-income",
		Registration: "typereg-f0m-income", Taxpayer: "taxpayer-f0m-income", TaxType: "income_tax",
		EffectiveDate: "2026-04-01", FiscalYearStart: "2026-01-01",
		AppliedAt: time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC),
	}
	if err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return recordRegistrationInstruction(ctx, tx, income)
	}); err != nil {
		t.Fatalf("record income start: %v", err)
	}
	var backs int
	if err := st.QueryRow(ctx, `SELECT count(*) FROM filing_back_period`).Scan(&backs); err != nil {
		t.Fatalf("count income back periods: %v", err)
	}
	if backs != 0 {
		t.Fatalf("income back periods = %d, want 0", backs)
	}
	consumer := NewRegistrationConsumer(nil, nil)
	if _, err := consumer.Instructions(ctx); err == nil {
		t.Fatal("nil store instructions error = nil, want error")
	}
}
