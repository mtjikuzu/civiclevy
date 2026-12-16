package audit

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func historyRecord() HistoryRecord {
	return HistoryRecord{
		Target:               "draft-1",
		TargetRevision:       1,
		Action:               "draft_created",
		Actor:                domain.PrincipalID("principal-1"),
		Office:               "A",
		Outcome:              "success",
		PreviousState:        "",
		NextState:            "draft",
		ChangedFields:        []string{"kind", "profile"},
		Reason:               "initial save",
		Purpose:              "party_draft",
		BasisReference:       "basis",
		Channel:              "self_service",
		CorrelationReference: "req-1",
	}
}

func TestWriteAndReadHistory(t *testing.T) {
	t.Parallel()
	if t.Context().Err() != nil {
		t.Fatal("context cancelled")
	}
	s := storetest.New(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	rec := historyRecord()

	if err := w.WriteHistory(t.Context(), s, rec); err != nil {
		t.Fatalf("WriteHistory = %v, want nil", err)
	}
	entries, err := ReadHistory(t.Context(), s, rec.Target)
	if err != nil {
		t.Fatalf("ReadHistory = %v, want nil", err)
	}
	if len(entries) != 1 {
		t.Fatalf("history entries = %d, want 1", len(entries))
	}
	e := entries[0]
	if e.Target != rec.Target || e.TargetRevision != rec.TargetRevision || e.Action != rec.Action {
		t.Fatalf("entry identity = %+v", e)
	}
	if e.Actor != string(rec.Actor) || e.Office != rec.Office || e.Channel != rec.Channel {
		t.Fatalf("entry context = %+v", e)
	}
	if len(e.ChangedFields) != 2 || e.ChangedFields[0] != "kind" || e.ChangedFields[1] != "profile" {
		t.Fatalf("changed fields = %v", e.ChangedFields)
	}
	if !e.RecordedAt.Equal(fixedTime()) {
		t.Fatalf("recorded_at = %v, want %v", e.RecordedAt, fixedTime())
	}
	if e.CorrelationReference != rec.CorrelationReference || e.Purpose != rec.Purpose {
		t.Fatalf("entry correlation = %+v", e)
	}
}

func TestWriteHistoryDefaultsFields(t *testing.T) {
	t.Parallel()
	if t.Context().Err() != nil {
		t.Fatal("context cancelled")
	}
	s := storetest.New(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	rec := historyRecord()
	rec.TargetRevision = 0
	rec.ChangedFields = nil

	if err := w.WriteHistory(t.Context(), s, rec); err != nil {
		t.Fatalf("WriteHistory = %v", err)
	}
	entries, err := ReadHistory(t.Context(), s, rec.Target)
	if err != nil {
		t.Fatalf("ReadHistory = %v", err)
	}
	if entries[0].TargetRevision != 0 {
		t.Fatalf("target revision = %d, want 0", entries[0].TargetRevision)
	}
	if entries[0].ChangedFields == nil || len(entries[0].ChangedFields) != 0 {
		t.Fatalf("changed fields = %v, want empty non-nil", entries[0].ChangedFields)
	}
}

func TestReadHistoryEmpty(t *testing.T) {
	t.Parallel()
	if t.Context().Err() != nil {
		t.Fatal("context cancelled")
	}
	s := storetest.New(t)
	entries, err := ReadHistory(t.Context(), s, "missing")
	if err != nil {
		t.Fatalf("ReadHistory = %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("entries = %d, want 0", len(entries))
	}
}

func TestHistoryTriggerRejectsMutation(t *testing.T) {
	t.Parallel()
	if t.Context().Err() != nil {
		t.Fatal("context cancelled")
	}
	s := storetest.New(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	if err := w.WriteHistory(t.Context(), s, historyRecord()); err != nil {
		t.Fatalf("WriteHistory = %v", err)
	}
	if _, err := s.Exec(t.Context(), "UPDATE history_record SET reason = 'tampered'"); err == nil {
		t.Fatal("UPDATE history_record = nil, want trigger error")
	}
	if _, err := s.Exec(t.Context(), "DELETE FROM history_record"); err == nil {
		t.Fatal("DELETE history_record = nil, want trigger error")
	}
}

func TestHistoryRollsBackWithTransaction(t *testing.T) {
	t.Parallel()
	if t.Context().Err() != nil {
		t.Fatal("context cancelled")
	}
	s := storetest.New(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := w.WriteHistory(ctx, tx, historyRecord()); err != nil {
			return err
		}
		return errors.New("injected failure")
	})
	if err == nil {
		t.Fatal("WithTx = nil, want error")
	}
	entries, err := ReadHistory(t.Context(), s, historyRecord().Target)
	if err != nil {
		t.Fatalf("ReadHistory = %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("entries after rollback = %d, want 0", len(entries))
	}
}

func TestHistoryWriteReadErrors(t *testing.T) {
	t.Parallel()
	if t.Context().Err() != nil {
		t.Fatal("context cancelled")
	}
	s := storetest.New(t)
	s.Close()
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	if err := w.WriteHistory(t.Context(), s, historyRecord()); err == nil {
		t.Fatal("WriteHistory on closed store = nil, want error")
	}
	if _, err := ReadHistory(t.Context(), s, "draft-1"); err == nil {
		t.Fatal("ReadHistory on closed store = nil, want error")
	}
}
