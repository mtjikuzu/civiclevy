package payments

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	watchAccount      = "ACC-WATCH"
	watchRegistration = "REG-WATCH"
	watchTaxpayer     = "TP-WATCH"
	watchPlanRef      = "plan-watch-1"
	watchLiabilityOne = "LIAB-W1"
	watchLiabilityTwo = "LIAB-W2"
	watchBaseDay      = "2026-12-15"
)

type watchFixture struct {
	store *Store
	pack  *countrypack.Pack
}

func newWatchFixture(t *testing.T) watchFixture {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	return watchFixture{store: openHistoryStore(t), pack: pack}
}

func (f watchFixture) seedPlan(t *testing.T, dueDates, refs []string) {
	t.Helper()
	base, err := time.Parse(time.DateOnly, watchBaseDay)
	if err != nil {
		t.Fatal(err)
	}
	row := storedPlan{
		Reference: watchPlanRef, AccountReference: watchAccount,
		RegistrationReference: watchRegistration, TaxpayerReference: watchTaxpayer,
		TaxType: "vat", Currency: f.pack.Currency, FractionalDigits: f.pack.FractionalDigits,
		Track: countrypack.PlanTrackStandard, TermMonths: len(dueDates), Method: PlanMethodAnnuity,
		ArrearsMinor: int64(len(dueDates)) * 15000, AcceptedTerms: true,
		TermsSHA256: strings.Repeat("a", 64), State: PlanStateActive, Maker: "maker-watch",
		ApprovedBySystem: true, InstalmentLiabilityReferences: refs,
		PackVersion: f.pack.Edition, Revision: 1, CreatedAt: base, UpdatedAt: base,
	}
	items := make([]storedPlanInstalment, 0, len(dueDates))
	for index, due := range dueDates {
		items = append(items, storedPlanInstalment{
			PlanReference: watchPlanRef, Number: index + 1, DueDate: due,
			CapitalMinor: 10000, InterestMinor: 500,
		})
	}
	err = f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := insertPlan(ctx, tx, row); err != nil {
			return err
		}
		return insertPlanInstalments(ctx, tx, items)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (f watchFixture) seedFact(t *testing.T, ref, due, settlement string, revision int, at time.Time) {
	t.Helper()
	payload := liabilityTestJSON(t, func(m map[string]any) {
		m["liability_reference"] = ref
		m["account_reference"] = watchAccount
		m["registration_reference"] = watchRegistration
		m["tax_type"] = "vat"
		m["currency"] = f.pack.Currency
		m[liabilityTestOriginField] = "plan"
		m["due_date"] = due
		m[liabilityTestSettlementField] = settlement
		m[liabilityTestRevisionField] = revision
		amount := "150.00"
		if settlement == liabilitySettlementSettled {
			amount = "0.00"
		}
		m[liabilityTestOpenField] = map[string]any{liabilityTestComponent: amount}
	})
	receiver := NewLiabilityFactReceiver(f.store, f.pack, clock.NewFixedClock(at))
	if err := receiver.Receive(t.Context(), payload); err != nil {
		t.Fatalf("receive fact %s/%d: %v", ref, revision, err)
	}
}

func watchDay(t *testing.T, raw string) time.Time {
	t.Helper()
	day, err := time.Parse(time.DateOnly, raw)
	if err != nil {
		t.Fatal(err)
	}
	return day.Add(12 * time.Hour)
}

func watchPlanState(t *testing.T, st *Store) (string, int) {
	t.Helper()
	var state string
	var revision int
	err := st.QueryRow(t.Context(), `SELECT state, revision FROM payments.plan
		WHERE reference = $1`, watchPlanRef).Scan(&state, &revision)
	if err != nil {
		t.Fatalf("read watch plan %s: %v", watchPlanRef, err)
	}
	return state, revision
}

func watchCount(t *testing.T, st *Store, eventType string) int {
	t.Helper()
	var count int
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox
		WHERE event_type = $1 AND subject = $2`, eventType, watchPlanRef).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func watchHistoryCount(t *testing.T, st *Store, action string) int {
	t.Helper()
	var count int
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM core.history_record
		WHERE target_kind = 'plan' AND target = $1 AND action = $2`,
		watchPlanRef, action).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func runWatch(t *testing.T, f watchFixture, day string, request string) {
	t.Helper()
	job := PlanWatch{Store: f.store, Pack: f.pack, Clock: clock.NewFixedClock(watchDay(t, day))}
	if err := job.RunDaily(t.Context(), request); err != nil {
		t.Fatalf("plan watch %s on %s: %v", request, day, err)
	}
}

func TestPlanWatchMovesUnpaidInstalmentIntoGrace(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.seedPlan(t,
		[]string{"2027-01-01", "2027-02-01"}, []string{watchLiabilityOne, watchLiabilityTwo})
	f.seedFact(t, watchLiabilityOne, "2027-01-01", liabilitySettlementOpen, 1, watchDay(t, watchBaseDay))
	f.seedFact(t, watchLiabilityTwo, "2027-02-01", liabilitySettlementOpen, 1, watchDay(t, watchBaseDay))
	runWatch(t, f, "2027-01-02", "plan-watch-first")
	state, revision := watchPlanState(t, f.store)
	if state != PlanStateInGrace || revision != 2 {
		t.Fatalf("plan after overdue day = %s rev %d, want in_grace rev 2", state, revision)
	}
	if got := watchCount(t, f.store, PlanInGraceType); got != 1 {
		t.Fatalf("warnings = %d, want 1", got)
	}
	assertWatchWarning(t, f.store)
	if got := watchHistoryCount(t, f.store, planActionInGrace); got != 1 {
		t.Fatalf("in_grace history rows = %d, want 1", got)
	}
	runWatch(t, f, "2027-01-02", "plan-watch-second")
	state, revision = watchPlanState(t, f.store)
	if state != PlanStateInGrace || revision != 2 {
		t.Fatalf("plan after second run = %s rev %d, want in_grace rev 2", state, revision)
	}
	if got := watchCount(t, f.store, PlanInGraceType); got != 1 {
		t.Fatalf("warnings after second run = %d, want 1", got)
	}
	if got := watchHistoryCount(t, f.store, planActionInGrace); got != 1 {
		t.Fatalf("in_grace history rows after second run = %d, want 1", got)
	}
}

func assertWatchWarning(t *testing.T, st *Store) {
	t.Helper()
	var schema, reference, instalment, due, amount, graceUntil string
	err := st.QueryRow(t.Context(), `SELECT data->>'schema_id', data->>'reference',
		data->>'instalment_number', data->>'due_date', data->>'amount', data->>'grace_until'
		FROM payments.outbox WHERE event_type = $1 AND subject = $2`,
		PlanInGraceType, watchPlanRef).Scan(&schema, &reference, &instalment, &due, &amount, &graceUntil)
	if err != nil || schema != SchemaPlanInGrace || reference != watchPlanRef ||
		instalment != "1" || due != "2027-01-01" || amount != "105.00" || graceUntil != "2027-01-15" {
		t.Fatalf("warning payload = %q/%q/%q/%q/%q/%q, %v",
			schema, reference, instalment, due, amount, graceUntil, err)
	}
}

func TestPlanWatchRestoresPlanSettledInsideGrace(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.seedPlan(t, []string{"2027-01-01"}, []string{watchLiabilityOne})
	f.seedFact(t, watchLiabilityOne, "2027-01-01", liabilitySettlementOpen, 1, watchDay(t, watchBaseDay))
	runWatch(t, f, "2027-01-02", "plan-watch-grace")
	state, _ := watchPlanState(t, f.store)
	if state != PlanStateInGrace {
		t.Fatalf("plan before settlement = %s, want in_grace", state)
	}
	f.seedFact(t, watchLiabilityOne, "2027-01-01", liabilitySettlementSettled, 2, watchDay(t, "2027-01-10"))
	runWatch(t, f, "2027-01-10", "plan-watch-restore")
	state, revision := watchPlanState(t, f.store)
	if state != PlanStateActive || revision != 3 {
		t.Fatalf("restored plan = %s rev %d, want active rev 3", state, revision)
	}
	if got := watchHistoryCount(t, f.store, planActionGraceCleared); got != 1 {
		t.Fatalf("grace cleared history rows = %d, want 1", got)
	}
	if got := watchCount(t, f.store, PlanInGraceType); got != 1 {
		t.Fatalf("warnings after restore = %d, want 1", got)
	}
	runWatch(t, f, "2027-01-10", "plan-watch-restore-again")
	state, revision = watchPlanState(t, f.store)
	if state != PlanStateActive || revision != 3 {
		t.Fatalf("repeat restore = %s rev %d, want active rev 3", state, revision)
	}
}

func TestPlanWatchLeavesPlanInGraceWhenSettledAfterGrace(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.seedPlan(t, []string{"2027-01-01"}, []string{watchLiabilityOne})
	f.seedFact(t, watchLiabilityOne, "2027-01-01", liabilitySettlementOpen, 1, watchDay(t, watchBaseDay))
	runWatch(t, f, "2027-01-02", "plan-watch-late-open")
	f.seedFact(t, watchLiabilityOne, "2027-01-01", liabilitySettlementSettled, 2, watchDay(t, "2027-01-20"))
	runWatch(t, f, "2027-01-20", "plan-watch-late-check")
	state, revision := watchPlanState(t, f.store)
	if state != PlanStateInGrace || revision != 2 {
		t.Fatalf("plan settled after grace = %s rev %d, want in_grace rev 2", state, revision)
	}
	if got := watchHistoryCount(t, f.store, planActionGraceCleared); got != 0 {
		t.Fatalf("grace cleared history rows = %d, want 0", got)
	}
}

func TestPlanWatchSendsOneReminderAndWarningPerDay(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.seedPlan(t,
		[]string{"2027-01-01", "2027-01-15"}, []string{watchLiabilityOne, watchLiabilityTwo})
	f.seedFact(t, watchLiabilityOne, "2027-01-01", liabilitySettlementOpen, 1, watchDay(t, watchBaseDay))
	f.seedFact(t, watchLiabilityTwo, "2027-01-15", liabilitySettlementOpen, 1, watchDay(t, watchBaseDay))
	runWatch(t, f, "2027-01-08", "plan-watch-day-one")
	runWatch(t, f, "2027-01-08", "plan-watch-day-two")
	state, revision := watchPlanState(t, f.store)
	if state != PlanStateInGrace || revision != 2 {
		t.Fatalf("plan on reminder and warning day = %s rev %d, want in_grace rev 2", state, revision)
	}
	if got := watchCount(t, f.store, PlanInGraceType); got != 1 {
		t.Fatalf("warnings after repeat = %d, want 1", got)
	}
	if got := watchCount(t, f.store, PlanInstalmentReminderType); got != 1 {
		t.Fatalf("reminders after repeat = %d, want 1", got)
	}
	assertWatchReminder(t, f.store)
}

func assertWatchReminder(t *testing.T, st *Store) {
	t.Helper()
	var schema, reference, instalment, due, amount string
	err := st.QueryRow(t.Context(), `SELECT data->>'schema_id', data->>'reference',
		data->>'instalment_number', data->>'due_date', data->>'amount'
		FROM payments.outbox WHERE event_type = $1 AND subject = $2`,
		PlanInstalmentReminderType, watchPlanRef).Scan(&schema, &reference, &instalment, &due, &amount)
	if err != nil || schema != SchemaPlanInstalmentReminder || reference != watchPlanRef ||
		instalment != "2" || due != "2027-01-15" || amount != "105.00" {
		t.Fatalf("reminder payload = %q/%q/%q/%q/%q, %v",
			schema, reference, instalment, due, amount, err)
	}
}

func TestLiabilityFactTracksPlanInstalmentSettlement(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.seedPlan(t, []string{"2027-01-01"}, []string{watchLiabilityOne})
	f.seedFact(t, watchLiabilityOne, "2027-01-01", liabilitySettlementSettled, 1, watchDay(t, "2027-01-10"))
	assertWatchSettledOn(t, f.store, "2027-01-10")
	if _, err := f.store.Exec(t.Context(), `UPDATE payments.plan_instalment
		SET settled_on = NULL WHERE plan_reference = $1`, watchPlanRef); err != nil {
		t.Fatal(err)
	}
	runWatch(t, f, "2027-01-10", "plan-watch-settled-fallback")
	state, _ := watchPlanState(t, f.store)
	if state != PlanStateActive {
		t.Fatalf("plan with settled fallback = %s, want active", state)
	}
	f.seedFact(t, watchLiabilityOne, "2027-01-01", liabilitySettlementOpen, 2, watchDay(t, "2027-01-11"))
	assertWatchSettledOn(t, f.store, "")
	f.seedFact(t, watchLiabilityOne, "2027-01-01", liabilitySettlementSettled, 1, watchDay(t, "2027-01-10"))
	assertWatchSettledOn(t, f.store, "")
}

func assertWatchSettledOn(t *testing.T, st *Store, want string) {
	t.Helper()
	var settledOn string
	err := st.QueryRow(t.Context(), `SELECT COALESCE(settled_on::text, '')
		FROM payments.plan_instalment WHERE plan_reference = $1 AND number = 1`,
		watchPlanRef).Scan(&settledOn)
	if err != nil || settledOn != want {
		t.Fatalf("settled_on = %q, want %q, err=%v", settledOn, want, err)
	}
}

func TestPlanWatchGuards(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	at := watchDay(t, watchBaseDay)
	c := clock.NewFixedClock(at)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	st := openHistoryStore(t)
	for _, job := range []PlanWatch{{}, {Store: st}, {Pack: pack}, {Store: st, Pack: pack}} {
		if err := job.RunDaily(ctx, "plan-watch-missing"); !errors.Is(err, domain.ErrUnavailable) {
			t.Fatalf("incomplete plan watch job = %v", err)
		}
	}
	job := PlanWatch{Store: st, Pack: pack, Clock: c}
	worker, err := NewJobWorker(ctx, st, c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Start(ctx, JobPlanWatch, at); err != nil {
		t.Fatal(err)
	}
	requireJobRunning(t, job.RunDaily(ctx, "plan-watch-active"))
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := job.RunDaily(cancelled, "plan-watch-cancelled"); err == nil {
		t.Fatal("cancelled plan watch run succeeded")
	}
}

func TestPlanWatchRejectsBadPackTimezone(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.seedPlan(t, []string{"2027-01-01"}, []string{watchLiabilityOne})
	badPack := *f.pack
	badPack.Timezone = "Not/AZone"
	job := PlanWatch{Store: f.store, Pack: &badPack, Clock: clock.NewFixedClock(watchDay(t, "2027-01-02"))}
	if err := job.RunDaily(t.Context(), "plan-watch-bad-pack"); err == nil {
		t.Fatal("plan watch with bad timezone succeeded")
	}
	state, revision := watchPlanState(t, f.store)
	if state != PlanStateActive || revision != 1 {
		t.Fatalf("bad pack moved plan = %s rev %d", state, revision)
	}
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return syncPlanInstalmentSettlement(ctx, tx, &badPack, LiabilityFact{
			LiabilityReference: watchLiabilityOne, Settlement: liabilitySettlementSettled,
		}, watchDay(t, "2027-01-10"))
	})
	if err == nil {
		t.Fatal("settlement tracking with bad timezone succeeded")
	}
}
