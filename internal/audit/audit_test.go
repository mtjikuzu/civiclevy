package audit

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func fixedTime() time.Time {
	return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
}

func testRecord() Record {
	return Record{
		Actor:     domain.PrincipalID("principal-1"),
		Office:    "A",
		RequestID: "req-1",
		Action:    "decision",
		Target:    "application-1",
		Outcome:   "approved",
		Reason:    "",
	}
}

type row struct {
	actor, office, requestID, action, target, outcome, reason string
	recordedAt                                                time.Time
}

func scanRow(t *testing.T, s *store.Store, id int64) row {
	t.Helper()
	var r row
	err := s.QueryRow(t.Context(),
		`SELECT actor, office, request_id, action, target, outcome, reason, recorded_at
		 FROM audit_record WHERE id = $1`, id,
	).Scan(&r.actor, &r.office, &r.requestID, &r.action, &r.target, &r.outcome, &r.reason, &r.recordedAt)
	if err != nil {
		t.Fatalf("scan audit row: %v", err)
	}
	return r
}

func countRows(t *testing.T, s *store.Store) int64 {
	t.Helper()
	var n int64
	if err := s.QueryRow(t.Context(), "SELECT count(*) FROM audit_record").Scan(&n); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	return n
}

func TestWriteRecordsRow(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	rec := testRecord()

	if err := w.Write(t.Context(), s, rec); err != nil {
		t.Fatalf("Write = %v, want nil", err)
	}
	if got := countRows(t, s); got != 1 {
		t.Fatalf("rows = %d, want 1", got)
	}

	got := scanRow(t, s, 1)
	if got.actor != string(rec.Actor) || got.office != rec.Office || got.requestID != rec.RequestID {
		t.Fatalf("row identity = %+v, want actor/office/requestID from record", got)
	}
	if got.action != rec.Action || got.target != rec.Target || got.outcome != rec.Outcome {
		t.Fatalf("row action fields = %+v", got)
	}
	if !got.recordedAt.Equal(fixedTime()) {
		t.Fatalf("recorded_at = %v, want %v", got.recordedAt, fixedTime())
	}
}

func TestProtectedReadHelper(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))

	err := w.ProtectedRead(t.Context(), s, domain.PrincipalID("p"), "B", "req-2", "party-1", "law")
	if err != nil {
		t.Fatalf("ProtectedRead = %v", err)
	}
	got := scanRow(t, s, 1)
	if got.action != ActionProtectedRead || got.outcome != OutcomeRead {
		t.Fatalf("action/outcome = %q/%q, want protected_read/read", got.action, got.outcome)
	}
}

func TestRefusalHelper(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))

	err := w.Refusal(t.Context(), s, domain.PrincipalID("p"), "B", "req-3", "party-1", "duplicate")
	if err != nil {
		t.Fatalf("Refusal = %v", err)
	}
	got := scanRow(t, s, 1)
	if got.action != ActionRefusal || got.outcome != OutcomeRefused {
		t.Fatalf("action/outcome = %q/%q, want refusal/refused", got.action, got.outcome)
	}
}

func TestTriggerRejectsUpdateAndDelete(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))

	if err := w.Write(t.Context(), s, testRecord()); err != nil {
		t.Fatalf("Write = %v", err)
	}

	if _, err := s.Exec(t.Context(), "UPDATE audit_record SET reason = 'tampered'"); err == nil {
		t.Fatal("UPDATE audit_record = nil, want trigger error")
	} else {
		assertAppendOnlyError(t, err)
	}

	if _, err := s.Exec(t.Context(), "DELETE FROM audit_record"); err == nil {
		t.Fatal("DELETE FROM audit_record = nil, want trigger error")
	} else {
		assertAppendOnlyError(t, err)
	}

	if got := countRows(t, s); got != 1 {
		t.Fatalf("rows after rejected mutations = %d, want 1", got)
	}
}

func assertAppendOnlyError(t *testing.T, err error) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("error %v is not a PostgreSQL error", err)
	}
}

func TestRolledBackTransactionLeavesNoAuditRow(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))

	err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := w.Write(ctx, tx, testRecord()); err != nil {
			return err
		}
		return errors.New("injected failure after audit write")
	})
	if err == nil {
		t.Fatal("WithTx = nil, want error")
	}

	if got := countRows(t, s); got != 0 {
		t.Fatalf("rows after rollback = %d, want 0", got)
	}
}

func TestCommittedTransactionKeepsAuditRow(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))

	err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return w.Write(ctx, tx, testRecord())
	})
	if err != nil {
		t.Fatalf("WithTx = %v, want nil", err)
	}
	if got := countRows(t, s); got != 1 {
		t.Fatalf("rows after commit = %d, want 1", got)
	}
}
