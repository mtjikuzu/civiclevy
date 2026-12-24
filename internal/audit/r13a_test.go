package audit

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

type storedAuditRow struct {
	actor, office, requestID, action, target, outcome, reason string
	purpose, channel, targetKind                              string
}

func readStoredAuditRow(t *testing.T, s *store.Store, requestID string) storedAuditRow {
	t.Helper()
	var r storedAuditRow
	err := s.QueryRow(t.Context(),
		`SELECT actor, office, request_id, action, target, outcome, reason,
		        purpose, channel, target_kind
		 FROM audit_record WHERE request_id = $1`, requestID,
	).Scan(&r.actor, &r.office, &r.requestID, &r.action, &r.target, &r.outcome,
		&r.reason, &r.purpose, &r.channel, &r.targetKind)
	if err != nil {
		t.Fatalf("read audit_record for %q: %v", requestID, err)
	}
	return r
}

func TestR13aEventRoundTrip(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		record     func(*Writer, *store.Store) error
		action     string
		outcome    string
		event      Event
		auditTargt string
	}{
		{
			name: "read_ok",
			record: func(w *Writer, s *store.Store) error {
				return w.RecordRead(t.Context(), s, Event{
					Actor: domain.PrincipalID("principal-checker-a"), Office: "A",
					Channel: ChannelStaff, Purpose: PurposeReadDetail,
					Correlation: "req-read", Target: "party-1",
					TargetKind: "taxpayer", Reason: "taxpayer_lookup",
				})
			},
			action: ActionProtectedRead, outcome: OutcomeSuccess,
			event: Event{
				Actor: domain.PrincipalID("principal-checker-a"), Office: "A",
				Channel: ChannelStaff, Purpose: PurposeReadDetail,
				Correlation: "req-read", Target: "party-1",
				TargetKind: "taxpayer", Reason: "taxpayer_lookup",
			},
			auditTargt: "party-1",
		},
		{
			name: "read_denied",
			record: func(w *Writer, s *store.Store) error {
				return w.RecordReadDenied(t.Context(), s, Event{
					Actor: domain.PrincipalID("principal-other"), Office: "unassigned",
					Channel: ChannelSelfService, Purpose: PurposeReadHistory,
					Correlation: "req-denied", Target: "taxpayer-status",
					TargetKind: "taxpayer-status", Reason: "forbidden",
				})
			},
			action: ActionRefusal, outcome: OutcomeDenied,
			event: Event{
				Actor: domain.PrincipalID("principal-other"), Office: "unassigned",
				Channel: ChannelSelfService, Purpose: PurposeReadHistory,
				Correlation: "req-denied", Target: "taxpayer-status",
				TargetKind: "taxpayer-status", Reason: "forbidden",
			},
			auditTargt: "taxpayer-status",
		},
		{
			name: "action_failed",
			record: func(w *Writer, s *store.Store) error {
				return w.RecordActionFailed(t.Context(), s, Event{
					Actor: domain.PrincipalID("principal-maker-a"), Office: "A",
					Channel: ChannelStaff, Purpose: "registration_decision",
					Correlation: "req-failed", Target: "application-1",
					TargetKind: "registration-application", Reason: "stale_revision",
				})
			},
			action: ActionRefusal, outcome: OutcomeFailed,
			event: Event{
				Actor: domain.PrincipalID("principal-maker-a"), Office: "A",
				Channel: ChannelStaff, Purpose: "registration_decision",
				Correlation: "req-failed", Target: "application-1",
				TargetKind: "registration-application", Reason: "stale_revision",
			},
			auditTargt: "application-1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := storetest.NewAdmin(t)
			w := NewWriter(clock.NewFixedClock(fixedTime()))
			if err := tc.record(w, s); err != nil {
				t.Fatalf("record event: %v", err)
			}

			auditRow := readStoredAuditRow(t, s, tc.event.Correlation)
			if auditRow.actor != string(tc.event.Actor) || auditRow.office != tc.event.Office ||
				auditRow.action != tc.action || auditRow.target != tc.auditTargt ||
				auditRow.outcome != tc.outcome || auditRow.reason != tc.event.Reason ||
				auditRow.purpose != tc.event.Purpose || auditRow.channel != tc.event.Channel ||
				auditRow.targetKind != tc.event.TargetKind {
				t.Fatalf("audit_record row = %+v", auditRow)
			}

			entries, err := ReadHistory(t.Context(), s, tc.event.TargetKind)
			if err != nil {
				t.Fatalf("ReadHistory: %v", err)
			}
			if len(entries) != 1 {
				t.Fatalf("history rows for target kind %q = %d, want 1", tc.event.TargetKind, len(entries))
			}
			entry := entries[0]
			if entry.Actor != string(tc.event.Actor) || entry.Office != tc.event.Office ||
				entry.Channel != tc.event.Channel || entry.Purpose != tc.event.Purpose ||
				entry.CorrelationReference != tc.event.Correlation || entry.Reason != tc.event.Reason ||
				entry.Outcome != tc.outcome || entry.TargetKind != tc.event.TargetKind ||
				entry.Action != tc.action || entry.Target != tc.event.TargetKind {
				t.Fatalf("history entry = %+v", entry)
			}
			if !entry.RecordedAt.Equal(fixedTime()) {
				t.Fatalf("recorded_at = %v, want %v", entry.RecordedAt, fixedTime())
			}
		})
	}
}

func TestR13aEventErrors(t *testing.T) {
	t.Parallel()
	t.Run("fallback_target", func(t *testing.T) {
		t.Parallel()
		s := storetest.NewAdmin(t)
		w := NewWriter(clock.NewFixedClock(fixedTime()))
		if err := w.RecordRead(t.Context(), s, Event{
			Actor: domain.PrincipalID("principal-service"), Office: "A",
			Channel: ChannelService, Purpose: PurposeReadRecipient,
			Correlation: "req-fallback", Target: "trader-enquiry", Reason: "read",
		}); err != nil {
			t.Fatalf("RecordRead fallback target: %v", err)
		}
		entries, err := ReadHistory(t.Context(), s, "trader-enquiry")
		if err != nil || len(entries) != 1 || entries[0].TargetKind != "" {
			t.Fatalf("fallback history = %+v, %v", entries, err)
		}
	})
	t.Run("audit_unavailable", func(t *testing.T) {
		t.Parallel()
		s := storetest.NewAdmin(t)
		w := NewWriter(clock.NewFixedClock(fixedTime()))
		s.Close()
		if err := w.Write(t.Context(), s, testRecord()); err == nil {
			t.Fatal("Write on closed store = nil, want error")
		}
		if err := w.RecordActionFailed(t.Context(), s, Event{
			Actor: domain.PrincipalID("principal-owner"), Office: "A",
			Channel: ChannelSelfService, Purpose: "registration_decision",
			Correlation: "req-closed", Target: "draft-1", TargetKind: "registration-application",
			Reason: "forbidden",
		}); err == nil {
			t.Fatal("RecordActionFailed on closed store = nil, want error")
		}
	})
	t.Run("history_unavailable", func(t *testing.T) {
		t.Parallel()
		s := storetest.NewAdmin(t)
		w := NewWriter(clock.NewFixedClock(fixedTime()))
		if _, err := s.Exec(t.Context(), `ALTER TABLE history_record RENAME TO history_record_gone`); err != nil {
			t.Fatalf("rename history_record: %v", err)
		}
		if err := w.RecordRead(t.Context(), s, Event{
			Actor: domain.PrincipalID("principal-checker-a"), Office: "A",
			Channel: ChannelStaff, Purpose: PurposeReadDetail,
			Correlation: "req-history-gone", Target: "party-1", TargetKind: "taxpayer",
			Reason: "taxpayer_lookup",
		}); err == nil {
			t.Fatal("RecordRead with missing history table = nil, want error")
		}
	})
}

func TestR13aWriteRoundTrip(t *testing.T) {
	t.Parallel()
	records := []struct {
		name string
		rec  HistoryRecord
	}{
		{
			name: "draft",
			rec: HistoryRecord{
				Target: "draft-1", TargetRevision: 1, Action: "draft_created",
				Actor: domain.PrincipalID("principal-owner"), Office: "A",
				Outcome: OutcomeSuccess, NextState: "draft",
				ChangedFields: []string{"kind", "purpose", "profile"},
				Purpose:       "party_draft", Channel: "self_service", CorrelationReference: "req-create",
			},
		},
		{
			name: "approval",
			rec: HistoryRecord{
				Target: "application-1", TargetRevision: 2, Action: "application_approved",
				Actor: domain.PrincipalID("principal-checker-a"), Office: "A",
				Outcome: OutcomeSuccess, PreviousState: "submitted", NextState: "approved",
				ChangedFields: []string{"state"}, Reason: "verified", Purpose: "registration_decision",
				Channel: "staff", CorrelationReference: "req-approve",
			},
		},
	}
	for _, tc := range records {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertR13aWriteRoundTrip(t, tc.rec)
		})
	}
}

func assertR13aWriteRoundTrip(t *testing.T, rec HistoryRecord) {
	t.Helper()
	s := storetest.NewAdmin(t)
	w := NewWriter(clock.NewFixedClock(fixedTime()))
	if err := w.WriteHistory(t.Context(), s, rec); err != nil {
		t.Fatalf("WriteHistory: %v", err)
	}
	entries, err := ReadHistory(t.Context(), s, rec.Target)
	if err != nil {
		t.Fatalf("ReadHistory: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("history rows = %d, want 1", len(entries))
	}
	got := entries[0]
	if got.Target != rec.Target || got.TargetRevision != rec.TargetRevision ||
		got.Action != rec.Action || got.Actor != string(rec.Actor) ||
		got.Office != rec.Office || got.Outcome != rec.Outcome ||
		got.PreviousState != rec.PreviousState || got.NextState != rec.NextState ||
		got.Reason != rec.Reason || got.Purpose != rec.Purpose ||
		got.Channel != rec.Channel || got.CorrelationReference != rec.CorrelationReference ||
		got.TargetKind != "" || !got.RecordedAt.Equal(fixedTime()) {
		t.Fatalf("history entry = %+v, want %+v", got, rec)
	}
	if len(got.ChangedFields) != len(rec.ChangedFields) {
		t.Fatalf("changed fields = %v, want %v", got.ChangedFields, rec.ChangedFields)
	}
	for i := range got.ChangedFields {
		if got.ChangedFields[i] != rec.ChangedFields[i] {
			t.Fatalf("changed fields = %v, want %v", got.ChangedFields, rec.ChangedFields)
		}
	}
}
