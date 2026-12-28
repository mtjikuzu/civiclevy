package audit

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func transitionRecord() HistoryRecord {
	return HistoryRecord{
		Target:               "draft-e1a-1",
		TargetKind:           "registration-application",
		TargetRevision:       1,
		Action:               "application_approved",
		Actor:                domain.PrincipalID("principal-checker-a"),
		Office:               "A",
		Outcome:              OutcomeSuccess,
		PreviousState:        "submitted",
		NextState:            "approved",
		ChangedFields:        []string{"state"},
		Reason:               "clear",
		Purpose:              "registration_decision",
		BasisReference:       "basis-e1a",
		Channel:              ChannelStaff,
		CorrelationReference: "req-e1a",
	}
}

type auditOutboxRow struct {
	eventID, specVersion, eventType, source, subject string
	revision, sequence                               int
	envelope                                         outbox.Event
}

func readAuditOutboxRows(t *testing.T, db interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, subject string) []auditOutboxRow {
	t.Helper()
	rows, err := db.Query(t.Context(),
		`SELECT event_id, specversion, event_type, source, subject, revision, sequence, envelope
		 FROM domain_events_outbox WHERE subject = $1 ORDER BY revision, sequence`, subject)
	if err != nil {
		t.Fatalf("query outbox: %v", err)
	}
	defer rows.Close()
	out := make([]auditOutboxRow, 0)
	for rows.Next() {
		var row auditOutboxRow
		var envelope []byte
		if err := rows.Scan(&row.eventID, &row.specVersion, &row.eventType, &row.source,
			&row.subject, &row.revision, &row.sequence, &envelope); err != nil {
			t.Fatalf("scan outbox: %v", err)
		}
		if err := json.Unmarshal(envelope, &row.envelope); err != nil {
			t.Fatalf("decode outbox envelope: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate outbox: %v", err)
	}
	return out
}

func TestE1aWriteHistoryAppendsVersionedCloudEvent(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	rec := transitionRecord()
	err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return w.WriteHistory(ctx, tx, rec)
	})
	if err != nil {
		t.Fatalf("WriteHistory transition: %v", err)
	}
	rows := readAuditOutboxRows(t, s, rec.Target)
	if len(rows) != 1 {
		t.Fatalf("outbox rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.specVersion != "1.0" || row.source != outbox.Source ||
		row.eventType != outbox.EventType(rec.Action) || row.subject != rec.Target ||
		row.revision != rec.TargetRevision || row.sequence != 1 {
		t.Fatalf("outbox row = %+v", row)
	}
	e := row.envelope
	if e.SpecVersion != "1.0" || e.ID != row.eventID || e.Source != outbox.Source ||
		e.Type != outbox.EventType(rec.Action) || e.Subject != rec.Target ||
		!e.Time.Equal(fixedTime()) || e.Sequence != 1 {
		t.Fatalf("CloudEvent envelope = %+v", e)
	}
	if e.ID != outbox.EventID(rec.Target, rec.TargetRevision, 1, rec.Action, rec.PreviousState, rec.NextState) {
		t.Fatalf("event id = %q, want deterministic transition id", e.ID)
	}
	if e.Data.Target != rec.Target || e.Data.TargetKind != rec.TargetKind ||
		e.Data.Revision != rec.TargetRevision || e.Data.Action != rec.Action ||
		e.Data.PreviousState != rec.PreviousState || e.Data.NextState != rec.NextState ||
		e.Data.Actor != string(rec.Actor) || e.Data.Office != rec.Office ||
		e.Data.Outcome != rec.Outcome || e.Data.Reason != rec.Reason ||
		e.Data.Purpose != rec.Purpose || e.Data.BasisReference != rec.BasisReference ||
		e.Data.Channel != rec.Channel || e.Data.CorrelationReference != rec.CorrelationReference {
		t.Fatalf("CloudEvent data = %+v", e.Data)
	}
	if len(e.Data.ChangedFields) != 1 || e.Data.ChangedFields[0] != "state" {
		t.Fatalf("changed fields = %v", e.Data.ChangedFields)
	}
}

func TestE1aWriteHistorySkipsOutboxForNonTransitions(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	records := []HistoryRecord{
		{Target: "draft-e1a-2", Action: "draft_created", NextState: "draft"},
		{Target: "draft-e1a-2", Action: "draft_revised", PreviousState: "draft", NextState: "draft"},
		{Target: "party-e1a-2", Action: "segmentation_recorded", NextState: "medium"},
	}
	for _, rec := range records {
		rec.Actor = domain.PrincipalID("principal-1")
		rec.Office = "A"
		rec.Outcome = OutcomeSuccess
		rec.Channel = ChannelService
		rec.CorrelationReference = "req-nontransition"
		if err := w.WriteHistory(t.Context(), s, rec); err != nil {
			t.Fatalf("WriteHistory(%s): %v", rec.Action, err)
		}
	}
	if got := scalarCount(t, s, `SELECT count(*) FROM domain_events_outbox WHERE subject IN ('draft-e1a-2', 'party-e1a-2')`); got != 0 {
		t.Fatalf("outbox rows for non-transitions = %d, want 0", got)
	}
}

func scalarCount(t *testing.T, db interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := db.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("scalar count %q: %v", query, err)
	}
	return n
}

func TestE1aMultipleTransitionsInOneTransactionAreOrderedAndDistinct(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	approved := transitionRecord()
	completed := transitionRecord()
	completed.Action = "registration_completed"
	completed.PreviousState = "approved"
	completed.NextState = "completed"
	completed.Purpose = "registration_completion"
	completed.Reason = ""

	err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := w.WriteHistory(ctx, tx, approved); err != nil {
			return err
		}
		return w.WriteHistory(ctx, tx, completed)
	})
	if err != nil {
		t.Fatalf("WriteHistory pair: %v", err)
	}
	rows := readAuditOutboxRows(t, s, approved.Target)
	if len(rows) != 2 {
		t.Fatalf("outbox rows = %d, want 2", len(rows))
	}
	if rows[0].sequence != 1 || rows[1].sequence != 2 {
		t.Fatalf("sequences = %d/%d, want 1/2", rows[0].sequence, rows[1].sequence)
	}
	if rows[0].revision != approved.TargetRevision || rows[1].revision != approved.TargetRevision {
		t.Fatalf("revisions = %d/%d, want %d", rows[0].revision, rows[1].revision, approved.TargetRevision)
	}
	if rows[0].eventID == rows[1].eventID {
		t.Fatal("approval and completion share event id")
	}
	if rows[0].envelope.Data.Action != approved.Action || rows[1].envelope.Data.Action != completed.Action {
		t.Fatalf("event actions = %q/%q", rows[0].envelope.Data.Action, rows[1].envelope.Data.Action)
	}
}

func TestE1aRollbackRemovesTransitionHistoryAndOutboxTogether(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	rec := transitionRecord()
	err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := w.WriteHistory(ctx, tx, rec); err != nil {
			return err
		}
		return errors.New("forced rollback after transition")
	})
	if err == nil {
		t.Fatal("WithTx = nil, want forced rollback error")
	}
	if got := scalarCount(t, s, `SELECT count(*) FROM history_record WHERE target = $1`, rec.Target); got != 0 {
		t.Fatalf("history rows after rollback = %d, want 0", got)
	}
	if rows := readAuditOutboxRows(t, s, rec.Target); len(rows) != 0 {
		t.Fatalf("outbox rows after rollback = %d, want 0", len(rows))
	}
}
