package accounting

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	holdStartDay    = "2026-01-10"
	holdEndDay      = "2026-01-20"
	holdThroughDay  = "2026-01-30"
	holdDueDay      = "2026-01-01"
	holdTestSource  = "urn:civiclevy:test"
	holdAuditSource = "urn:civiclevy:audit"
	accountHoldRef  = "ACCOUNT-WIDE"
	holdDisputeKind = "dispute"
	holdLiftDay     = "2026-01-15"
)

func holdDay(t *testing.T, day string) time.Time {
	t.Helper()
	value, err := time.Parse(time.DateOnly, day)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func holdMoney(t *testing.T, pack *countrypack.Pack, minor int64) *domain.Money {
	t.Helper()
	return new(chargeMoney(t, pack, minor))
}

func holdPackWith(t *testing.T, pack *countrypack.Pack, kind string, policy countrypack.HoldPolicy) *countrypack.Pack {
	t.Helper()
	changed := *pack
	changed.Accounting.Holds = maps.Clone(pack.Accounting.Holds)
	changed.Accounting.Holds[kind] = policy
	return &changed
}

func postHoldAssessment(t *testing.T, f assessmentFixture, ref string, minor int64) {
	t.Helper()
	payload := f.Handoff(ref, minor)
	payload["due_date"], payload["statutory_due_date"] = holdDueDay, holdDueDay
	f.post(t, payload)
}

func TestHoldStopsInterestForHeldDays(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	postHoldAssessment(t, f, "HOLD-INT", 1_000_000)
	pack := holdPackWith(t, f.Pack, holdDisputeKind, countrypack.HoldPolicy{StopsInterest: true})
	holds := Holds{Store: f.store, Pack: pack, Clock: f.Clock}
	end := holdDay(t, holdEndDay)
	placed, err := holds.Place(t.Context(), HoldPlacement{
		Source: holdAuditSource, Reference: "HOLD-INT-1", Kind: holdDisputeKind,
		Account: f.firstAccountReference(t), Liability: timelineLiability,
		EffectiveFrom: holdDay(t, holdStartDay), EffectiveTo: &end,
	})
	if err != nil || placed.State != holdStateActive || placed.Revision != 1 ||
		placed.Stops != (HoldStops{StopsInterest: true}) {
		t.Fatalf("placed hold = %+v, %v", placed, err)
	}
	charges := latePaymentCharges(t, f)
	first := bringInterest(t, f, charges, "2026-01-09")
	if first == 0 {
		t.Fatal("interest before the hold posted nothing")
	}
	if held := bringInterest(t, f, charges, "2026-01-19"); held != 0 {
		t.Fatal("the ten held days posted interest")
	}
	after := bringInterest(t, f, charges, holdThroughDay)
	if after == 0 || after == first {
		t.Fatalf("interest after the hold = %d, first = %d", after, first)
	}
	var ok bool
	err = f.store.QueryRow(t.Context(), `SELECT
		(SELECT sum(posted_minor) FROM charge WHERE component='INTRES')=6575
		AND (SELECT due_minor FROM charge WHERE component='INTRES' ORDER BY id DESC LIMIT 1)=6575
		AND (SELECT covers_to FROM charge WHERE component='INTRES' ORDER BY id DESC LIMIT 1)='2026-01-30'
		AND (SELECT count(*) FROM charge WHERE component='INTRES')=2`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("held interest total = %v, %v", ok, err)
	}
	if open := openTaxMinor(t, f, liabilityIDAt(t, f)); open != 1_000_000 {
		t.Fatalf("open tax after held days = %d, want 1000000", open)
	}
}

func TestHoldOnStatedAmountChargesOnlyRemainder(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	postHoldAssessment(t, f, "HOLD-SLICE", 5_000_000)
	holds := Holds{Store: f.store, Pack: f.Pack, Clock: f.Clock}
	placed, err := holds.Place(t.Context(), HoldPlacement{
		Source: holdAuditSource, Reference: "HOLD-SLICE-1", Kind: holdDisputeKind,
		Account: f.firstAccountReference(t), Liability: timelineLiability,
		Amount: holdMoney(t, f.Pack, 3_500_000), EffectiveFrom: holdDay(t, holdDueDay),
	})
	if err != nil || placed.Amount == nil || placed.Amount.MinorUnits() != 3_500_000 {
		t.Fatalf("placed slice hold = %+v, %v", placed, err)
	}
	run, err := StartChargesRun(t.Context(), f.store, f.Clock, f.Pack, holdThroughDay)
	if err != nil {
		t.Fatal(err)
	}
	if done := processChargesRun(t, f, run.ID); done.State != finished || done.Processed != 1 {
		t.Fatalf("charges run = %+v", done)
	}
	var ok bool
	err = f.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM charge WHERE basis_minor=1500000 AND component IN ('INTRES','LPPEN'))=2
		AND (SELECT due_minor FROM charge WHERE component='INTRES')=14795
		AND (SELECT posted_minor FROM charge WHERE component='INTRES')=14795
		AND (SELECT due_minor FROM charge WHERE component='LPPEN')=150000
		AND (SELECT posted_minor FROM charge WHERE component='LPPEN')=150000
		AND (SELECT sum(amount_minor) FROM ledger_line WHERE component='INTRES' AND liability_id IS NOT NULL)=14795
		AND (SELECT sum(amount_minor) FROM ledger_line WHERE component='LPPEN' AND liability_id IS NOT NULL)=150000`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("charges on the unheld slice = %v, %v", ok, err)
	}
}

func TestHoldLiftedInPastRecalculatesLaterDays(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	postHoldAssessment(t, f, "HOLD-LIFT", 1_000_000)
	holds := Holds{Store: f.store, Pack: f.Pack, Clock: f.Clock}
	planned := holdDay(t, holdEndDay)
	placed, err := holds.Place(t.Context(), HoldPlacement{
		Source: holdAuditSource, Reference: "HOLD-LIFT-1", Kind: holdDisputeKind,
		Account: f.firstAccountReference(t), Liability: timelineLiability,
		EffectiveFrom: holdDay(t, holdStartDay), EffectiveTo: &planned,
	})
	if err != nil || placed.State != holdStateActive {
		t.Fatalf("placed hold = %+v, %v", placed, err)
	}
	charges := latePaymentCharges(t, f)
	if bringInterest(t, f, charges, holdThroughDay) == 0 {
		t.Fatal("interest under the hold posted nothing")
	}
	var queued int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM recalculation WHERE cause='hold_placed'`).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("recalculation before lift = %d, %v", queued, err)
	}
	lifted, err := holds.Lift(t.Context(), HoldLift{
		Source: holdAuditSource, Reference: "HOLD-LIFT-1", EffectiveTo: holdDay(t, holdLiftDay),
	})
	if err != nil || lifted.State != holdStateLifted || lifted.Revision != 2 ||
		lifted.EffectiveTo == nil || !lifted.EffectiveTo.Equal(holdDay(t, holdLiftDay)) {
		t.Fatalf("lifted hold = %+v, %v", lifted, err)
	}
	var queuedAt string
	err = f.store.QueryRow(t.Context(), `SELECT from_day::text FROM recalculation
		WHERE cause='hold_lifted' AND done_at IS NULL`).Scan(&queuedAt)
	if err != nil || queuedAt != holdLiftDay {
		t.Fatalf("lifted recalculation = %q, %v", queuedAt, err)
	}
	if bringInterest(t, f, charges, holdThroughDay) == 0 {
		t.Fatal("recalculation after the lift posted nothing")
	}
	var ok bool
	err = f.store.QueryRow(t.Context(), `SELECT
		(SELECT sum(posted_minor) FROM charge WHERE component='INTRES')=8219
		AND (SELECT due_minor FROM charge WHERE component='INTRES' ORDER BY id DESC LIMIT 1)=8219`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("interest after lifting in the past = %v, %v", ok, err)
	}
	if id := bringInterest(t, f, charges, holdThroughDay); id != 0 {
		t.Fatalf("second recalculation posted entry %d", id)
	}
}

func TestHoldPlacementAndLiftValidation(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	postHoldAssessment(t, f, "HOLD-LIFE", 1_000_000)
	charges := latePaymentCharges(t, f)
	if bringInterest(t, f, charges, holdThroughDay) == 0 {
		t.Fatal("interest fixture posted nothing")
	}
	holds := Holds{Store: f.store, Pack: f.Pack, Clock: f.Clock}
	account := f.firstAccountReference(t)
	if _, err := (Holds{}).Place(t.Context(), HoldPlacement{Source: "a", Reference: "b", Kind: holdDisputeKind,
		Account: account, EffectiveFrom: holdDay(t, holdDueDay)}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty hold service = %v", err)
	}
	if _, err := (Holds{}).Lift(t.Context(), HoldLift{Source: "a", Reference: "b"}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty lift service = %v", err)
	}
	other, err := domain.NewMoney("DEF", f.Pack.FractionalDigits, 100)
	if err != nil {
		t.Fatal(err)
	}
	early := holdDay(t, "2025-12-31")
	base := HoldPlacement{
		Source: holdTestSource, Reference: "BAD", Kind: holdDisputeKind, Account: account, Liability: timelineLiability,
		EffectiveFrom: holdDay(t, "2026-01-05"),
	}
	for name, change := range map[string]func(*HoldPlacement){
		"missing source":     func(in *HoldPlacement) { in.Source = "" },
		"missing reference":  func(in *HoldPlacement) { in.Reference = "" },
		"unknown kind":       func(in *HoldPlacement) { in.Kind = "suspension" },
		"end before start":   func(in *HoldPlacement) { in.EffectiveTo = &early },
		"zero amount":        func(in *HoldPlacement) { in.Amount = holdMoney(t, f.Pack, 0) },
		"unscoped amount":    func(in *HoldPlacement) { in.Liability = ""; in.Amount = holdMoney(t, f.Pack, 100) },
		"negative amount":    func(in *HoldPlacement) { in.Amount = holdMoney(t, f.Pack, -1) },
		"foreign currency":   func(in *HoldPlacement) { in.Amount = &other },
		"unknown account":    func(in *HoldPlacement) { in.Account = "missing" },
		"unknown liability":  func(in *HoldPlacement) { in.Liability = "missing" },
		"zero effective day": func(in *HoldPlacement) { in.EffectiveFrom = time.Time{} },
	} {
		invalid := base
		change(&invalid)
		if _, err := holds.Place(t.Context(), invalid); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := placeHold(ctx, tx, nil, base, f.Clock.Now())
		return err
	}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("nil pack placement = %v", err)
	}
	checkHoldReplay(t, f, holds, base)
	checkHoldLift(t, f, holds, base)
	checkInvalidLiftRange(t, f, holds, base)
}

func checkHoldReplay(t *testing.T, f assessmentFixture, holds Holds, base HoldPlacement) {
	t.Helper()
	request := HoldPlacement{Source: base.Source, Reference: accountHoldRef, Kind: "refund_verify",
		Account: base.Account, EffectiveFrom: base.EffectiveFrom}
	placed, err := holds.Place(t.Context(), request)
	if err != nil || placed.LiabilityID != nil || placed.Stops != (HoldStops{}) || placed.State != holdStateActive {
		t.Fatalf("account-wide hold = %+v, %v", placed, err)
	}
	replay, err := holds.Place(t.Context(), request)
	if err != nil || replay.ID != placed.ID || replay.Revision != 1 {
		t.Fatalf("replayed hold = %+v, %v", replay, err)
	}
	conflict := base
	conflict.Reference = accountHoldRef
	if _, err := holds.Place(t.Context(), conflict); err == nil {
		t.Fatal("different content under an existing reference accepted")
	}
	var ok bool
	err = f.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM accounting.hold WHERE hold_reference='ACCOUNT-WIDE')=1
		AND (SELECT count(*) FROM core.history_record WHERE target_kind='hold'
		     AND target='ACCOUNT-WIDE' AND action='hold_placed' AND target_revision=1)=1
		AND (SELECT count(*) FROM recalculation WHERE cause='hold_placed'
		     AND from_day='2026-01-05' AND done_at IS NULL)=1`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("placement evidence = %v, %v", ok, err)
	}
}

func checkHoldLift(t *testing.T, f assessmentFixture, holds Holds, base HoldPlacement) {
	t.Helper()
	var ok bool
	if _, err := holds.Lift(t.Context(), HoldLift{Source: base.Source, Reference: "missing"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("lift missing hold = %v", err)
	}
	lifted, err := holds.Lift(t.Context(), HoldLift{
		Source: holdTestSource, Reference: accountHoldRef, EffectiveTo: holdDay(t, holdEndDay),
	})
	if err != nil || lifted.State != holdStateLifted || lifted.Revision != 2 {
		t.Fatalf("lifted account-wide hold = %+v, %v", lifted, err)
	}
	again, err := holds.Lift(t.Context(), HoldLift{
		Source: holdTestSource, Reference: accountHoldRef, EffectiveTo: holdDay(t, holdEndDay),
	})
	if err != nil || again.Revision != 2 {
		t.Fatalf("replayed lift = %+v, %v", again, err)
	}
	_, err = holds.Lift(t.Context(), HoldLift{
		Source: holdTestSource, Reference: accountHoldRef, EffectiveTo: holdDay(t, "2026-01-21"),
	})
	if de, ok := errors.AsType[*domain.Error](err); !ok || de.Reason() != domain.ReasonInvalidState {
		t.Fatalf("second lift with different end = %v", err)
	}
	err = f.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM core.history_record WHERE target_kind='hold'
		     AND target='ACCOUNT-WIDE' AND action='hold_lifted' AND previous_state='active'
		     AND next_state='lifted' AND target_revision=2)=1
		AND (SELECT state='lifted' AND revision=2 FROM accounting.hold
		     WHERE hold_reference='ACCOUNT-WIDE')`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("lift evidence = %v, %v", ok, err)
	}
}

func checkInvalidLiftRange(t *testing.T, f assessmentFixture, holds Holds, pending HoldPlacement) {
	t.Helper()
	pending.Reference = "LIFT-RANGE"
	started, err := holds.Place(t.Context(), pending)
	if err != nil {
		t.Fatal(err)
	}
	_, err = holds.Lift(t.Context(), HoldLift{
		Source: pending.Source, Reference: pending.Reference, EffectiveTo: pending.EffectiveFrom.AddDate(0, 0, -1),
	})
	if de, ok := errors.AsType[*domain.Error](err); !ok || de.Reason() != domain.ReasonInvalidState {
		t.Fatalf("lift before start = %v", err)
	}
	var state string
	if err := f.store.QueryRow(t.Context(), `SELECT state FROM accounting.hold WHERE id=$1`, started.ID).Scan(&state); err != nil || state != holdStateActive {
		t.Fatalf("hold after refused lift = %q, %v", state, err)
	}
	lifted, err := holds.Lift(t.Context(), HoldLift{Source: pending.Source, Reference: pending.Reference})
	if err != nil || lifted.EffectiveTo == nil || !lifted.EffectiveTo.Equal(f.Clock.Now()) {
		t.Fatalf("lift at current instant = %+v, %v", lifted, err)
	}
}

func TestHoldExpiryJobLiftsEndedHolds(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	postHoldAssessment(t, f, "HOLD-EXP", 1_000_000)
	holds := Holds{Store: f.store, Pack: f.Pack, Clock: f.Clock}
	account := f.firstAccountReference(t)
	ended := holdDay(t, holdEndDay)
	future := f.Clock.Now().Add(-time.Hour) // The end day is still in progress.
	for _, in := range []HoldPlacement{
		{Source: holdTestSource, Reference: "ENDED", Kind: holdDisputeKind, Account: account,
			Liability: timelineLiability, EffectiveFrom: holdDay(t, holdStartDay), EffectiveTo: &ended},
		{Source: holdTestSource, Reference: "FUTURE", Kind: "refund_verify", Account: account,
			Liability: timelineLiability, EffectiveFrom: holdDay(t, holdStartDay), EffectiveTo: &future},
		{Source: holdTestSource, Reference: "OPEN", Kind: "refund_verify", Account: account,
			Liability: timelineLiability, EffectiveFrom: holdDay(t, holdStartDay)},
	} {
		if _, err := holds.Place(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}
	charges := latePaymentCharges(t, f)
	if bringInterest(t, f, charges, holdThroughDay) == 0 {
		t.Fatal("interest fixture posted nothing")
	}
	h := HoldExpiry{Store: f.store, Pack: f.Pack, Clock: f.Clock}
	if h.Name() != holdExpiryKind {
		t.Fatalf("job name = %q", h.Name())
	}
	day, err := f.Pack.LocalDay(f.Clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	resumeHoldExpiry(t, f, h, day)
	checkExpiredHolds(t, f)
	checkNextExpiryDay(t, f, h)
}

func resumeHoldExpiry(t *testing.T, f assessmentFixture, h HoldExpiry, day string) {
	t.Helper()
	worker := jobWorker(t, f.store, f.Clock.Now())
	run, err := worker.Start(t.Context(), holdExpiryKind, day, f.Pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	err = worker.Run(t.Context(), holdExpiryKind, run.ID, func(ctx context.Context, tx pgx.Tx, current JobRun) (string, error) {
		if current.Processed == 1 {
			return "", ErrStopJob
		}
		return h.liftEnded(ctx, tx, current)
	})
	if !errors.Is(err, ErrStopJob) {
		t.Fatalf("stop after first hold = %v", err)
	}
	if err := h.RunDaily(t.Context(), "hold-expiry"); err != nil {
		t.Fatal(err)
	}
	done, err := loadJob(t.Context(), f.store, run.ID)
	if err != nil || done.State != finished || done.Processed != 1 || done.AsOf != day {
		t.Fatalf("resumed hold expiry run = %+v, %v", done, err)
	}
}

func checkExpiredHolds(t *testing.T, f assessmentFixture) {
	t.Helper()
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT state='lifted' AND revision=2 AND effective_to='2026-01-20T00:00:00Z' FROM accounting.hold
		     WHERE hold_reference='ENDED')
		AND (SELECT state='active' AND revision=1 FROM accounting.hold WHERE hold_reference='FUTURE')
		AND (SELECT state='active' AND revision=1 FROM accounting.hold WHERE hold_reference='OPEN')
		AND (SELECT count(*) FROM core.history_record WHERE target_kind='hold' AND target='ENDED'
		     AND action='hold_lifted' AND previous_state='active' AND next_state='lifted')=1
		AND (SELECT count(*) FROM recalculation WHERE cause='hold_lifted'
		     AND from_day='2026-01-20' AND done_at IS NULL)=1`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("expired hold evidence = %v, %v", ok, err)
	}
}

func checkNextExpiryDay(t *testing.T, f assessmentFixture, h HoldExpiry) {
	t.Helper()
	var ok bool
	if err := h.RunDaily(t.Context(), "same-day"); err != nil {
		t.Fatal(err)
	}
	var runs int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM job_run WHERE kind=$1`, holdExpiryKind).Scan(&runs); err != nil || runs != 1 {
		t.Fatalf("same-day job runs = %d, %v", runs, err)
	}
	next := HoldExpiry{Store: f.store, Pack: f.Pack, Clock: clock.NewFixedClock(f.Clock.Now().AddDate(0, 0, 1))}
	if err := next.RunDaily(t.Context(), "next-day"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.QueryRow(t.Context(), `SELECT state='lifted' FROM accounting.hold
		WHERE hold_reference='FUTURE'`).Scan(&ok); err != nil || !ok {
		t.Fatalf("hold after the end day = %v, %v", ok, err)
	}
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM job_run WHERE kind=$1 AND state='finished'`, holdExpiryKind).Scan(&runs); err != nil || runs != 2 {
		t.Fatalf("next-day job runs = %d, %v", runs, err)
	}
}

func TestHoldExpiryDailyEmptyAndValidation(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	h := HoldExpiry{Store: f.store, Pack: f.Pack, Clock: f.Clock}
	if err := h.RunDaily(t.Context(), "empty"); err != nil {
		t.Fatal(err)
	}
	day, err := f.Pack.LocalDay(f.Clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	var count int
	var state string
	err = f.store.QueryRow(t.Context(), `SELECT count(*), max(state) FROM job_run
		WHERE kind=$1 AND as_of=$2`, holdExpiryKind, day).Scan(&count, &state)
	if err != nil || count != 1 || state != finished {
		t.Fatalf("empty hold expiry run = %d %q, %v", count, state, err)
	}
	if err := h.RunDaily(t.Context(), "again"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM job_run WHERE kind=$1`, holdExpiryKind).Scan(&count); err != nil || count != 1 {
		t.Fatalf("repeated empty daily run = %d, %v", count, err)
	}
	for _, run := range []JobRun{{Checkpoint: "-1"}, {AsOf: "invalid"}} {
		if _, err := h.liftEnded(t.Context(), nil, run); err == nil {
			t.Errorf("invalid job input accepted: %+v", run)
		}
	}
	if err := (HoldExpiry{}).RunDaily(t.Context(), "missing"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty hold expiry job = %v", err)
	}
	bad := *f.Pack
	bad.Timezone = ""
	if err := (HoldExpiry{Store: f.store, Pack: &bad, Clock: f.Clock}).RunDaily(t.Context(), "zone"); err == nil {
		t.Fatal("missing timezone accepted")
	}
}
