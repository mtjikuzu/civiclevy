package accounting

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const firstNotice = "2026-01-01"

func noticePlus(days int) time.Time {
	return time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC).AddDate(0, 0, days)
}

func arrearsFixture(t *testing.T) *assessmentFixture {
	t.Helper()
	f := assessmentFixture{Fixtures: acctest.New(t)}
	f.Clock = clock.NewFixedClock(noticePlus(0))
	f.setupAssessment(t, &f.Clock)
	f.postPeriod(t, "FIRST", firstNotice, "2026-02-01", "2026-01-15", 100_000)
	return &f
}

func (f *assessmentFixture) escalate(t *testing.T, days int) []ArrearsEscalated {
	t.Helper()
	job := ArrearsEscalation{Store: f.store, Pack: f.Pack, Clock: clock.NewFixedClock(noticePlus(days))}
	if err := job.RunDaily(t.Context(), "arrears-test"); err != nil {
		t.Fatal(err)
	}
	rows, err := f.store.Query(t.Context(), `SELECT envelope FROM accounting.outbox
		WHERE event_type=$1 ORDER BY id`, arrearsEscalatedType)
	if err != nil {
		t.Fatal(err)
	}
	events, err := pgx.CollectRows(rows, pgx.RowTo[arrearsEvent])
	if err != nil {
		t.Fatal(err)
	}
	var payloads []ArrearsEscalated
	for _, event := range events {
		if event.Type != arrearsEscalatedType || event.Subject != event.Data.AccountReference ||
			event.Revision < 1 || !strings.HasPrefix(event.ID, "arrears-escalated:"+event.Subject+":") ||
			event.Data.Schema() != domain.VersionOne("ArrearsEscalated") {
			t.Fatalf("unexpected escalation envelope %+v", event)
		}
		payloads = append(payloads, event.Data)
	}
	return payloads
}

func TestArrearsEscalationPublishesOncePerNoticeBand(t *testing.T) {
	t.Parallel()
	f := arrearsFixture(t)
	f.Pack.Accounting.Arrears.EscalationAges = []int{30, 60}
	if events := f.escalate(t, 30); len(events) != 0 {
		t.Fatalf("age equal to band published %+v", events)
	}
	want := ArrearsEscalated{
		PayloadSchema:    domain.VersionOne("ArrearsEscalated"),
		AccountReference: f.firstAccountReference(t), Amount: "1000.00",
		OldestDueDate: "2026-01-15", PaymentNoticeDate: firstNotice, AgeBandDays: 30,
	}
	for _, day := range []int{31, 31, 32, 60} {
		if events := f.escalate(t, day); len(events) != 1 || events[0] != want {
			t.Fatalf("day %d published %+v, want only %+v", day, events, want)
		}
	}
	if events := f.escalate(t, 61); len(events) != 2 || events[1].AgeBandDays != 60 {
		t.Fatalf("second band events = %+v", events)
	}
}

func TestArrearsEscalationSkipsCollectionHolds(t *testing.T) {
	t.Parallel()
	f := arrearsFixture(t)
	for i, kind := range []string{"dispute", "relief", "plan", "extension"} {
		stops := kind != "extension"
		insertTimelineHold(t, *f, timelineHoldSpec{
			reference: kind, kind: kind, accountWide: kind == "relief", collection: stops,
			from: noticePlus(30 + i).Format(time.RFC3339), until: noticePlus(32 + i).Format(time.RFC3339), state: "active",
		})
		events := f.escalate(t, 31+i)
		if stops && len(events) != 0 || !stops && len(events) != 1 {
			t.Fatalf("%s hold published %+v", kind, events)
		}
	}
}

func (f *assessmentFixture) payFirstDebt(t *testing.T, day int) {
	t.Helper()
	f.Clock = clock.NewFixedClock(noticePlus(day))
	if err := f.pay(t, "PAY-FIRST", 100_000); err != nil {
		t.Fatal(err)
	}
}

func (f *assessmentFixture) postSecondDebt(t *testing.T) {
	t.Helper()
	f.Clock = clock.NewFixedClock(noticePlus(40))
	f.postPeriod(t, "SECOND", "2026-02-01", "2026-03-01", "2026-02-25", 50_000)
}

func TestArrearsEscalationResetsAfterPayment(t *testing.T) {
	t.Parallel()
	f := arrearsFixture(t)
	if events := f.escalate(t, 31); len(events) != 1 {
		t.Fatalf("initial events = %+v", events)
	}
	f.payFirstDebt(t, 35)
	f.postSecondDebt(t)
	events := f.escalate(t, 71)
	if len(events) != 2 || events[1].Amount != "500.00" || events[1].OldestDueDate != "2026-02-25" ||
		events[1].PaymentNoticeDate != "2026-02-10" || events[1].AgeBandDays != 30 {
		t.Fatalf("expected a new escalation for the second debt, got %+v", events)
	}
}

func TestArrearsEscalationKeepsBandWhenOldestDebtChanges(t *testing.T) {
	t.Parallel()
	f := arrearsFixture(t)
	if events := f.escalate(t, 31); len(events) != 1 {
		t.Fatalf("initial events = %+v", events)
	}
	f.postSecondDebt(t)
	f.payFirstDebt(t, 57)
	if events := f.escalate(t, 71); len(events) != 1 {
		t.Fatalf("partial settlement repeated a band: %+v", events)
	}
}

func TestArrearsEscalationResumesAndCatchesUp(t *testing.T) {
	t.Parallel()
	f := arrearsFixture(t)
	w := jobWorker(t, f.store, noticePlus(31))
	run, err := w.Start(t.Context(), arrearsEscalationKind, "2026-02-01", f.Pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	// An unavailable outbox must stop the run before the checkpoint advances.
	admin := postingFixture{store: f.store}
	runPrivileged(t, admin, `REVOKE USAGE ON SEQUENCE accounting.outbox_sequence_seq FROM civiclevy_accounting_runtime`)
	job := ArrearsEscalation{Store: f.store, Pack: f.Pack, Clock: clock.NewFixedClock(noticePlus(32))}
	if err := job.RunDaily(t.Context(), "retry"); err == nil {
		t.Fatal("job silently discarded an escalation")
	}
	failed, err := loadJob(t.Context(), f.store, run.ID)
	if err != nil || failed.State != stopped || failed.Processed != 0 {
		t.Fatalf("failed run = %+v, %v", failed, err)
	}
	runPrivileged(t, admin, `GRANT USAGE ON SEQUENCE accounting.outbox_sequence_seq TO civiclevy_accounting_runtime`)
	if events := f.escalate(t, 91); len(events) != 3 || events[0].AgeBandDays != 30 ||
		events[1].AgeBandDays != 60 || events[2].AgeBandDays != 90 {
		t.Fatalf("catch-up published %+v", events)
	}
	done, err := loadJob(t.Context(), f.store, run.ID)
	if err != nil || done.State != finished || done.Processed != 1 {
		t.Fatalf("resumed run = %+v, %v", done, err)
	}
}

func TestArrearsEscalationSkipsActivePlanAndIncompleteEvidence(t *testing.T) {
	t.Parallel()
	f := arrearsFixture(t)
	admin := postingFixture{store: f.store}
	runPrivileged(t, admin, `CREATE TABLE accounting.plan_marker (account_id bigint, plan_reference text, state text, activated_on date);
		INSERT INTO accounting.plan_marker SELECT id,'PLAN-1','active','2026-02-01' FROM accounting.taxpayer_account;
		GRANT SELECT ON accounting.plan_marker TO civiclevy_accounting_runtime`)
	if events := f.escalate(t, 31); len(events) != 0 {
		t.Fatalf("active plan published %+v", events)
	}
	runPrivileged(t, admin, `UPDATE accounting.plan_marker SET state='settled';
		CREATE TABLE accounting.import_progress (state text);
		INSERT INTO accounting.import_progress VALUES ('running');
		GRANT SELECT ON accounting.import_progress TO civiclevy_accounting_runtime`)
	if events := f.escalate(t, 32); len(events) != 0 {
		t.Fatalf("unfinished import published %+v", events)
	}
	runPrivileged(t, admin, `UPDATE accounting.import_progress SET state='finished';
		INSERT INTO accounting.recalculation (liability_id,from_day,cause,queued_at,done_at)
		SELECT id,'2026-01-01','test','2026-02-01','2026-02-04' FROM accounting.liability`)
	if events := f.escalate(t, 33); len(events) != 0 {
		t.Fatalf("pending recalculation published %+v", events)
	}
	if events := f.escalate(t, 34); len(events) != 1 {
		t.Fatalf("complete evidence published %+v", events)
	}
}

func TestArrearsEscalationRunDailyRejectsMissingDependencies(t *testing.T) {
	t.Parallel()
	if err := (ArrearsEscalation{}).RunDaily(t.Context(), "missing"); err == nil {
		t.Fatal("missing dependencies accepted")
	}
	at := clock.NewFixedClock(noticePlus(31))
	if err := (ArrearsEscalation{Store: &Store{}, Pack: &countrypack.Pack{}, Clock: at}).RunDaily(
		t.Context(), "zone"); err == nil {
		t.Fatal("missing timezone accepted")
	}
}
