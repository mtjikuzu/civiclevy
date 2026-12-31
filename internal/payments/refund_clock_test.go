package payments

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	clockTestClaim    = "refund-test"
	clockTestReason   = "information_request"
	interestDayFirst  = "2026-04-11"
	interestDaySecond = "2026-04-12"
	interestDayThird  = "2026-04-15"
	interestDayLast   = "2026-04-17"
	interestDayResume = "2026-04-14"
)

type mutableClock struct{ at time.Time }

func (c *mutableClock) Now() time.Time   { return c.at }
func (c *mutableClock) Set(at time.Time) { c.at = at }

type refundClockFixture struct {
	store *Store
	pack  *countrypack.Pack
	clock *mutableClock
}

func newRefundClockFixture(t *testing.T) refundClockFixture {
	t.Helper()
	return newRefundClockFixtureAt(t, time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC), refundSubmitted)
}

func newRefundClockFixtureAt(t *testing.T, accepted time.Time, state string) refundClockFixture {
	t.Helper()
	st := openHistoryStore(t)
	c := &mutableClock{at: accepted}
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Exec(t.Context(), `INSERT INTO payments.payout_account
		(reference, taxpayer, holder_name, account_identifier_cipher, account_identifier_index,
		 account_identifier_last_four, account_identifier_length, state, step_up_reference,
		 pack_version, created_at, updated_at)
		VALUES ('payout-test', $1, 'Test Holder', $2, 'payout-index', '0001', 12, 'verified',
		 'step-up', 'test-edition', $3, $3)`,
		payoutTestTaxpayer, []byte{1, 2, 3}, accepted)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Exec(t.Context(), `INSERT INTO payments.refund_claim
		(reference, taxpayer, account_reference, tax_type, payout_account_reference,
		 amount_minor, currency, fractional_digits, intake, state, requested_by, created_at, pack_version)
		VALUES ('refund-test', $1, $2, 'vat', 'payout-test', 1000, $3, $4, 'claim', $5,
		 'principal-owner', $6, 'test-edition')`,
		payoutTestTaxpayer, refundTestAccount, pack.Currency, pack.FractionalDigits, state, accepted)
	if err != nil {
		t.Fatal(err)
	}
	return refundClockFixture{store: st, pack: pack, clock: c}
}

func (f refundClockFixture) service() *RefundClockService {
	return NewRefundClockService(RefundClockDeps{Store: f.store, Pack: f.pack, Clock: f.clock})
}

func TestRefundClaimReadShowsClockAfterPause(t *testing.T) {
	t.Parallel()
	f := newRefundClockFixture(t)
	opened := time.Date(2026, time.January, 5, 8, 0, 0, 0, time.UTC)
	closed := time.Date(2026, time.January, 15, 9, 0, 0, 0, time.UTC)
	f.clock.Set(opened)
	if _, err := f.service().OpenPause(t.Context(), OpenRefundClockPause{
		ClaimReference: clockTestClaim, Reason: clockTestReason, OpenedAt: opened, ClosedAt: &closed,
	}); err != nil {
		t.Fatal(err)
	}
	f.clock.Set(time.Date(2026, time.January, 20, 15, 0, 0, 0, time.UTC))
	h := NewRefundClaimHandler(f.store, f.pack, f.clock, payoutRegistry(), refundLedger(f.pack.Currency))
	officer := auth.Principal{ID: "reviewer", Roles: []auth.Role{RoleRefundOfficer}}
	rec := payoutHTTP(t, h, officer, "GET", "/api/v1/refund-claims/refund-test", "")
	if rec.Code != 200 {
		t.Fatalf("read = %d %s", rec.Code, rec.Body.String())
	}
	var claim RefundClaim
	if err := json.Unmarshal(rec.Body.Bytes(), &claim); err != nil {
		t.Fatal(err)
	}
	if claim.DueDay != "2026-02-10" || claim.NetAgeDays != 9 || len(claim.Pauses) != 1 {
		t.Fatalf("clock = due %q net %d pauses %+v", claim.DueDay, claim.NetAgeDays, claim.Pauses)
	}
	pause := claim.Pauses[0]
	if pause.Reason != clockTestReason || !pause.OpenedAt.Equal(opened) ||
		pause.ClosedAt == nil || !pause.ClosedAt.Equal(closed) {
		t.Fatalf("pause = %+v", pause)
	}
}

func TestRefundClockOpenPauseTwiceKeepsOneOpenPause(t *testing.T) {
	t.Parallel()
	f := newRefundClockFixture(t)
	f.clock.Set(time.Date(2026, time.January, 5, 8, 0, 0, 0, time.UTC))
	svc := f.service()
	actorCtx := auth.WithPrincipal(t.Context(), auth.Principal{ID: payoutTestOwner, Roles: []auth.Role{auth.RoleApplicant}})
	first, err := svc.OpenPause(actorCtx, OpenRefundClockPause{
		ClaimReference: clockTestClaim, Reason: clockTestReason,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Set(time.Date(2026, time.January, 6, 9, 0, 0, 0, time.UTC))
	second, err := svc.OpenPause(t.Context(), OpenRefundClockPause{
		ClaimReference: clockTestClaim, Reason: clockTestReason,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !first.OpenedAt.Equal(second.OpenedAt) || second.ClosedAt != nil {
		t.Fatalf("second open pause = %+v, first %+v", second, first)
	}
	var open int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.refund_clock_pause
		WHERE claim_reference='refund-test' AND reason='information_request' AND closed_at IS NULL`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != 1 {
		t.Fatalf("open pauses = %d, want 1", open)
	}
	if _, err := svc.OpenPause(t.Context(), OpenRefundClockPause{
		ClaimReference: "missing", Reason: clockTestReason,
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing claim pause error = %v", err)
	}
	_, err = f.store.Exec(t.Context(), `UPDATE payments.refund_clock_pause SET reason='verification'`)
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("pause reason update = %v, want permission refusal", err)
	}
	_, err = f.store.Exec(t.Context(), `DELETE FROM payments.refund_clock_pause`)
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("pause delete = %v, want permission refusal", err)
	}
	if _, err := f.store.Exec(t.Context(), `UPDATE payments.refund_clock_pause
		SET closed_at = opened_at + interval '1 day'`); err != nil {
		t.Fatalf("close pause: %v", err)
	}
	_, err = f.store.Exec(t.Context(), `UPDATE payments.refund_clock_pause
		SET closed_at = closed_at + interval '1 day'`)
	if err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("closed pause update = %v, want immutable refusal", err)
	}
}

func TestRefundClockDailyJobClosesEndedPauses(t *testing.T) {
	t.Parallel()
	f := newRefundClockFixture(t)
	opened := time.Date(2026, time.January, 5, 12, 0, 0, 0, time.UTC)
	f.clock.Set(opened)
	if _, err := f.service().OpenPause(t.Context(), OpenRefundClockPause{
		ClaimReference: clockTestClaim, Reason: clockTestReason, OpenedAt: opened,
	}); err != nil {
		t.Fatal(err)
	}
	f.clock.Set(time.Date(2026, time.January, 19, 12, 0, 0, 0, time.UTC))
	job := RefundClock{Store: f.store, Pack: f.pack, Clock: f.clock}
	if err := job.RunDaily(t.Context(), "daily-early"); err != nil {
		t.Fatal(err)
	}
	assertOpenPauseCount(t, f.store, 1)
	f.clock.Set(time.Date(2026, time.January, 20, 12, 0, 0, 0, time.UTC))
	if err := job.RunDaily(t.Context(), "daily-closed"); err != nil {
		t.Fatal(err)
	}
	assertOpenPauseCount(t, f.store, 0)
	var closedAt time.Time
	var pauseID int64
	if err := f.store.QueryRow(t.Context(), `SELECT id, closed_at FROM payments.refund_clock_pause
		WHERE claim_reference='refund-test'`).Scan(&pauseID, &closedAt); err != nil {
		t.Fatal(err)
	}
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, closed, err := closeRefundClockPause(ctx, tx, pauseID, closedAt)
		if err != nil {
			return err
		}
		if closed {
			t.Fatal("closed pause was closed again")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if closedAt.UTC().Format(time.DateOnly) != "2026-01-19" {
		t.Fatalf("closed_at = %v, want 2026-01-19", closedAt)
	}
	f.clock.Set(time.Date(2026, time.January, 21, 12, 0, 0, 0, time.UTC))
	if err := job.RunDaily(t.Context(), "daily-repeat"); err != nil {
		t.Fatal(err)
	}
	var history int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM core.history_record
		WHERE target_kind='refund_claim' AND target='refund-test'
		  AND action='refund_clock_pause_closed'`).Scan(&history); err != nil {
		t.Fatal(err)
	}
	if history != 1 {
		t.Fatalf("pause close history = %d, want 1", history)
	}
}

func assertOpenPauseCount(t *testing.T, st *Store, want int) {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.refund_clock_pause
		WHERE closed_at IS NULL`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("open pauses = %d, want %d", count, want)
	}
}

func TestRefundClockServiceValidatesOpenPause(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.January, 5, 8, 0, 0, 0, time.UTC)
	loaded, err := testpack.Default(staticClock{at: now})
	if err != nil {
		t.Fatal(err)
	}
	svc := NewRefundClockService(RefundClockDeps{Store: &Store{}, Pack: loaded, Clock: staticClock{at: now}})
	if _, err := svc.OpenPause(t.Context(), OpenRefundClockPause{}); err == nil {
		t.Fatal("blank claim accepted")
	}
	if _, err := svc.OpenPause(t.Context(), OpenRefundClockPause{
		ClaimReference: clockTestClaim, Reason: "missing",
	}); err == nil {
		t.Fatal("unknown pause reason accepted")
	}
	early := now.Add(-time.Hour)
	if _, err := svc.OpenPause(t.Context(), OpenRefundClockPause{
		ClaimReference: clockTestClaim, Reason: clockTestReason, OpenedAt: now, ClosedAt: &early,
	}); err == nil {
		t.Fatal("pause closing before opening accepted")
	}
	var missing *RefundClockService
	if _, err := missing.OpenPause(t.Context(), OpenRefundClockPause{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil service error = %v", err)
	}
	if _, err := NewRefundClockService(RefundClockDeps{}).OpenPause(t.Context(), OpenRefundClockPause{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty deps error = %v", err)
	}
}

type staticClock struct{ at time.Time }

func (c staticClock) Now() time.Time { return c.at }

func TestRefundClockJobNameAndDependencies(t *testing.T) {
	t.Parallel()
	var job RefundClock
	if job.Name() != JobRefundClock {
		t.Fatalf("name = %q", job.Name())
	}
	if err := job.RunDaily(t.Context(), ""); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("RunDaily without dependencies = %v", err)
	}
	if _, err := job.closeEnded(t.Context(), nil, JobRun{Checkpoint: "bad"}); err == nil {
		t.Fatal("invalid close checkpoint accepted")
	}
}

func TestPauseCheckpointValues(t *testing.T) {
	t.Parallel()
	for checkpoint, want := range map[string]int64{"": 0, "42": 42} {
		got, err := pauseCheckpoint(checkpoint)
		if err != nil || got != want {
			t.Fatalf("checkpoint %q = %d, %v; want %d", checkpoint, got, err, want)
		}
	}
	for _, checkpoint := range []string{"bad", "-1"} {
		if _, err := pauseCheckpoint(checkpoint); err == nil {
			t.Fatalf("invalid checkpoint %q accepted", checkpoint)
		}
	}
}

func TestPauseClosingInstantBounds(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.January, 5, 8, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(staticClock{at: now})
	if err != nil {
		t.Fatal(err)
	}
	closing, err := pauseClosingInstant(pack, now, 15)
	if err != nil || closing.UTC().Format(time.DateOnly) != "2026-01-19" {
		t.Fatalf("closing instant = %v, %v", closing, err)
	}
	for _, tc := range []struct {
		pack *countrypack.Pack
		days int
	}{{nil, 15}, {pack, 0}, {&countrypack.Pack{Timezone: "Invalid/Zone"}, 15}} {
		if _, err := pauseClosingInstant(tc.pack, now, tc.days); err == nil {
			t.Fatalf("pauseClosingInstant(%v, %d) accepted", tc.pack, tc.days)
		}
	}
}

func TestRefundClockSummaryRejectsInvalidPack(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.January, 5, 8, 0, 0, 0, time.UTC)
	policy := RefundPolicy{LimitDays: 30, DayKind: RefundDayKindCalendar}
	if _, err := refundClockSummary(nil, policy, now, now, nil); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil pack summary error = %v", err)
	}
	badZone := &countrypack.Pack{Timezone: "Invalid/Zone"}
	if _, err := refundClockSummary(badZone, policy, now, now, nil); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("bad zone summary error = %v", err)
	}
	if _, err := refundClockSummary(badZone, policy, now, now,
		[]RefundClockPause{{Reason: clockTestReason, OpenedAt: now}}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("bad zone pause summary error = %v", err)
	}
	if _, err := delayPauses(badZone, []RefundClockPause{{Reason: clockTestReason, OpenedAt: now}}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("bad zone delay pauses error = %v", err)
	}
}

func TestRefundClockViewValidatesAndNormalizes(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.January, 5, 8, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(staticClock{at: now})
	if err != nil {
		t.Fatal(err)
	}
	closed := now
	if _, err := refundClockView(pack, RefundClaim{TaxType: "missing"}, []RefundClockPause{{
		Reason: clockTestReason, OpenedAt: now, ClosedAt: &closed,
	}}, now); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("claim without policy view error = %v", err)
	}
	invalidFloor := *pack
	invalidFloor.Payments.Refunds.TaxTypes = map[string]countrypack.RefundTaxPolicy{
		"vat": {IntakeMode: RefundIntakeClaim, PayoutFloor: "not-money", LimitDays: 30, DayKind: RefundDayKindCalendar},
	}
	if _, err := refundClockView(&invalidFloor, RefundClaim{TaxType: "vat", CreatedAt: now},
		nil, now); err == nil {
		t.Fatal("invalid payout floor clock view accepted")
	}
	clocked, err := refundClockView(pack, RefundClaim{TaxType: "vat", CreatedAt: now}, nil, now)
	if err != nil || clocked.Pauses == nil {
		t.Fatalf("nil pause view = %+v, %v", clocked, err)
	}
	invalidZone := *pack
	invalidZone.Timezone = "Invalid/Zone"
	if _, err := refundClockView(&invalidZone, RefundClaim{TaxType: "vat", CreatedAt: now}, nil, now); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("invalid zone clock view error = %v", err)
	}
}

type failingDB struct{}

func (failingDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, domain.ErrUnavailable
}

func (failingDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, domain.ErrUnavailable
}

func (failingDB) QueryRow(context.Context, string, ...any) pgx.Row { return nil }

func TestRefundClockStoreAndViewReadFailures(t *testing.T) {
	t.Parallel()
	if _, err := loadRefundClockPauses(t.Context(), failingDB{}, clockTestClaim); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("failing pause load error = %v", err)
	}
	now := time.Date(2026, time.January, 5, 8, 0, 0, 0, time.UTC)
	claim := RefundClaim{Reference: clockTestClaim, TaxType: "vat", CreatedAt: now}
	if _, err := loadRefundClockView(t.Context(), failingDB{}, nil, claim, now); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("failing clock view load error = %v", err)
	}
}

func TestRefundClockStoreWriteFailures(t *testing.T) {
	t.Parallel()
	f := newRefundClockFixture(t)
	opened := time.Date(2026, time.January, 5, 12, 0, 0, 0, time.UTC)
	if _, err := f.service().OpenPause(t.Context(), OpenRefundClockPause{
		ClaimReference: clockTestClaim, Reason: clockTestReason, OpenedAt: opened,
	}); err != nil {
		t.Fatal(err)
	}
	var pauseID int64
	if err := f.store.QueryRow(t.Context(), `SELECT id FROM payments.refund_clock_pause
		WHERE claim_reference='refund-test'`).Scan(&pauseID); err != nil {
		t.Fatal(err)
	}
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := saveRefundClockPause(ctx, tx, validatedPause{
			claimReference: clockTestClaim, reason: "", openedAt: opened,
		})
		return err
	})
	if err == nil {
		t.Fatal("blank reason pause accepted")
	}
	err = f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := closeRefundClockPause(ctx, tx, pauseID, opened.Add(-time.Hour))
		return err
	})
	if err == nil {
		t.Fatal("pause closed before opening accepted")
	}
}

func (f refundClockFixture) openClosedPause(t *testing.T, opened, closed time.Time) {
	t.Helper()
	if _, err := f.service().OpenPause(t.Context(), OpenRefundClockPause{
		ClaimReference: clockTestClaim, Reason: clockTestReason, OpenedAt: opened, ClosedAt: &closed,
	}); err != nil {
		t.Fatal(err)
	}
}

func (f refundClockFixture) runInterestJob(t *testing.T) error {
	t.Helper()
	return RefundClock{Store: f.store, Pack: f.pack, Clock: f.clock}.RunDaily(t.Context(), "interest")
}

func readInterestInstructions(t *testing.T, st *Store) []*paymentcontract.RefundInterestDueV2 {
	t.Helper()
	rows, err := st.Query(t.Context(), `SELECT data FROM payments.outbox
		WHERE event_type=$1 ORDER BY id`,
		paymentcontract.TypePrefix+paymentcontract.RefundInterestAction)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []*paymentcontract.RefundInterestDueV2
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		in, err := paymentcontract.Read(paymentcontract.RefundInterestAction, raw)
		if err != nil {
			t.Fatal(err)
		}
		due, ok := in.(*paymentcontract.RefundInterestDueV2)
		if !ok {
			t.Fatalf("interest instruction = %T", in)
		}
		out = append(out, due)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func assertInterestNotice(t *testing.T, st *Store, day string, days int) {
	t.Helper()
	var storedDay string
	var storedDays int
	var reference string
	err := st.QueryRow(t.Context(), `SELECT n.notice_day::text, n.days, i.reference
		FROM payments.refund_interest_notice n
		JOIN payments.instruction i ON i.id = n.instruction_id
		WHERE n.claim_reference=$1`, clockTestClaim).Scan(&storedDay, &storedDays, &reference)
	if err != nil || storedDay != day || storedDays != days ||
		reference != clockTestClaim+":"+day {
		t.Fatalf("notice day=%q days=%d reference=%q err=%v", storedDay, storedDays, reference, err)
	}
}

func TestRefundClockSendsLateIntervalForApprovedClaim(t *testing.T) {
	t.Parallel()
	f := newRefundClockFixtureAt(t, time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC), refundInterestClaimState)
	f.openClosedPause(t, time.Date(2026, time.March, 5, 8, 0, 0, 0, time.UTC),
		time.Date(2026, time.March, 15, 9, 0, 0, 0, time.UTC))
	f.clock.Set(time.Date(2026, time.April, 15, 12, 0, 0, 0, time.UTC))
	if err := f.runInterestJob(t); err != nil {
		t.Fatal(err)
	}
	due := readInterestInstructions(t, f.store)
	want := []paymentcontract.RefundInterestInterval{{From: interestDayFirst, To: interestDayThird}}
	if len(due) != 1 || due[0].RefundReference != clockTestClaim || due[0].SchemaVersion != 2 ||
		!slices.Equal(due[0].Intervals, want) {
		t.Fatalf("interest instructions = %+v, want %+v", due, want)
	}
	assertInterestNotice(t, f.store, interestDayThird, 5)
}

func TestRefundClockSendsSplitIntervalsAfterSecondPause(t *testing.T) {
	t.Parallel()
	f := newRefundClockFixtureAt(t, time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC), refundInterestClaimState)
	f.openClosedPause(t, time.Date(2026, time.March, 5, 8, 0, 0, 0, time.UTC),
		time.Date(2026, time.March, 15, 9, 0, 0, 0, time.UTC))
	f.openClosedPause(t, time.Date(2026, time.April, 13, 8, 0, 0, 0, time.UTC),
		time.Date(2026, time.April, 14, 9, 0, 0, 0, time.UTC))
	f.clock.Set(time.Date(2026, time.April, 17, 12, 0, 0, 0, time.UTC))
	if err := f.runInterestJob(t); err != nil {
		t.Fatal(err)
	}
	due := readInterestInstructions(t, f.store)
	want := []paymentcontract.RefundInterestInterval{
		{From: interestDayFirst, To: interestDaySecond},
		{From: interestDayResume, To: interestDayLast},
	}
	if len(due) != 1 || !slices.Equal(due[0].Intervals, want) {
		t.Fatalf("interest instructions = %+v, want %+v", due, want)
	}
	assertInterestNotice(t, f.store, interestDayLast, 6)
}

func TestRefundClockSendsNothingBeforeLimit(t *testing.T) {
	t.Parallel()
	f := newRefundClockFixtureAt(t, time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC), refundInterestClaimState)
	f.clock.Set(time.Date(2026, time.March, 25, 12, 0, 0, 0, time.UTC))
	if err := f.runInterestJob(t); err != nil {
		t.Fatal(err)
	}
	if due := readInterestInstructions(t, f.store); len(due) != 0 {
		t.Fatalf("interest instructions before limit = %+v", due)
	}
	var notices int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.refund_interest_notice`).Scan(&notices); err != nil {
		t.Fatal(err)
	}
	if notices != 0 {
		t.Fatalf("notices before limit = %d", notices)
	}
}

func TestRefundClockSendsOncePerDay(t *testing.T) {
	t.Parallel()
	f := newRefundClockFixtureAt(t, time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC), refundInterestClaimState)
	f.clock.Set(time.Date(2026, time.April, 15, 9, 0, 0, 0, time.UTC))
	if err := f.runInterestJob(t); err != nil {
		t.Fatal(err)
	}
	f.clock.Set(time.Date(2026, time.April, 15, 17, 0, 0, 0, time.UTC))
	if err := f.runInterestJob(t); err != nil {
		t.Fatal(err)
	}
	if due := readInterestInstructions(t, f.store); len(due) != 1 {
		t.Fatalf("interest instructions after second run = %+v", due)
	}
	var instructions, notices int
	if err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM payments.instruction WHERE message='refund_interest_due'),
		(SELECT count(*) FROM payments.refund_interest_notice)`).Scan(&instructions, &notices); err != nil {
		t.Fatal(err)
	}
	if instructions != 1 || notices != 1 {
		t.Fatalf("instructions=%d notices=%d, want 1 and 1", instructions, notices)
	}
}

func TestRefundClockCountsUnapprovedClaimButSendsOnlyAfterApproval(t *testing.T) {
	t.Parallel()
	f := newRefundClockFixtureAt(t, time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC), refundReserved)
	f.openClosedPause(t, time.Date(2026, time.March, 5, 8, 0, 0, 0, time.UTC),
		time.Date(2026, time.March, 15, 9, 0, 0, 0, time.UTC))
	f.clock.Set(time.Date(2026, time.April, 15, 12, 0, 0, 0, time.UTC))
	if err := f.runInterestJob(t); err != nil {
		t.Fatal(err)
	}
	if due := readInterestInstructions(t, f.store); len(due) != 0 {
		t.Fatalf("interest sent before approval = %+v", due)
	}
	if _, err := f.store.Exec(t.Context(), `UPDATE payments.refund_claim
		SET state=$2, revision=revision+1 WHERE reference=$1`, clockTestClaim, refundInterestClaimState); err != nil {
		t.Fatal(err)
	}
	if err := f.runInterestJob(t); err != nil {
		t.Fatal(err)
	}
	due := readInterestInstructions(t, f.store)
	want := []paymentcontract.RefundInterestInterval{{From: interestDayFirst, To: interestDayThird}}
	if len(due) != 1 || !slices.Equal(due[0].Intervals, want) {
		t.Fatalf("interest after approval = %+v, want %+v", due, want)
	}
}

func TestRefundClockInterestFailsClosedOnInvalidPack(t *testing.T) {
	t.Parallel()
	f := newRefundClockFixtureAt(t, time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC), refundInterestClaimState)
	f.clock.Set(time.Date(2026, time.April, 15, 12, 0, 0, 0, time.UTC))
	delete(f.pack.Payments.Refunds.TaxTypes, "vat")
	if err := f.runInterestJob(t); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing policy error = %v", err)
	}
	bad := newRefundClockFixtureAt(t, time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC), refundInterestClaimState)
	bad.pack.Timezone = "Invalid/Zone"
	bad.clock.Set(time.Date(2026, time.April, 15, 12, 0, 0, 0, time.UTC))
	if err := bad.runInterestJob(t); err == nil {
		t.Fatal("invalid timezone accepted")
	}
}

func TestRefundClockJobRejectsBadPackAndActiveRun(t *testing.T) {
	t.Parallel()
	f := newRefundClockFixture(t)
	opened := time.Date(2026, time.January, 5, 12, 0, 0, 0, time.UTC)
	if _, err := f.service().OpenPause(t.Context(), OpenRefundClockPause{
		ClaimReference: clockTestClaim, Reason: clockTestReason, OpenedAt: opened,
	}); err != nil {
		t.Fatal(err)
	}
	badPack := *f.pack
	badPack.Timezone = "Invalid/Zone"
	badJob := RefundClock{Store: f.store, Pack: &badPack, Clock: f.clock}
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := badJob.closeEnded(ctx, tx, JobRun{Cutoff: opened.AddDate(0, 0, 20), ID: 1})
		return err
	})
	if err == nil {
		t.Fatal("bad pack pause close accepted")
	}
	worker, err := NewJobWorker(t.Context(), f.store, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Start(t.Context(), JobRefundClock, opened.AddDate(0, 0, 20)); err != nil {
		t.Fatal(err)
	}
	job := RefundClock{Store: f.store, Pack: f.pack, Clock: f.clock}
	if err := job.RunDaily(t.Context(), "daily-active"); err == nil {
		t.Fatal("daily job ran over active run")
	}
}

func TestRefundClockTracksOnlyUnpaidResidualAfterSetOff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state    string
		residual int
		notices  int
	}{
		{RefundClaimStateAwaitingFunding, 500, 1},
		{RefundClaimStateSettledBySetOff, 0, 0},
	} {
		f := newRefundClockFixtureAt(t, time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC), refundApproved)
		_, err := f.store.Exec(t.Context(), `UPDATE payments.refund_claim
			SET state=$2, net_residual_minor=$3, voucher_number='V-1', revision=revision+1
			WHERE reference=$1`, clockTestClaim, tc.state, tc.residual)
		if err != nil {
			t.Fatal(err)
		}
		f.clock.Set(time.Date(2026, time.April, 15, 12, 0, 0, 0, time.UTC))
		if err := f.runInterestJob(t); err != nil {
			t.Fatal(err)
		}
		if got := len(readInterestInstructions(t, f.store)); got != tc.notices {
			t.Errorf("%s: got %d interest instructions, want %d", tc.state, got, tc.notices)
		}
	}
}
