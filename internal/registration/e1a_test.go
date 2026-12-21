package registration

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type e1aOutboxRow struct {
	eventID, specVersion, eventType, source, subject string
	revision, sequence                               int
	eventTime                                        time.Time
	envelope                                         outbox.Event
}

func readE1aOutbox(t *testing.T, s *store.Store, subject string) []e1aOutboxRow {
	t.Helper()
	rows, err := s.Query(t.Context(),
		`SELECT event_id, specversion, event_type, source, subject, revision, sequence,
		        event_time, envelope
		 FROM domain_events_outbox WHERE subject = $1
		 ORDER BY revision, sequence, id`, subject)
	if err != nil {
		t.Fatalf("query outbox: %v", err)
	}
	defer rows.Close()
	out := make([]e1aOutboxRow, 0)
	for rows.Next() {
		var row e1aOutboxRow
		var envelope []byte
		if err := rows.Scan(&row.eventID, &row.specVersion, &row.eventType, &row.source,
			&row.subject, &row.revision, &row.sequence, &row.eventTime, &envelope); err != nil {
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

func TestE1aConcurrentApprovalAndCompletionAppendTwoOrderedEvents(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	reference := completeSubmittedIndividual(t, s)
	submitted := readE1aOutbox(t, s.store, reference)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(reference), approveBody(t, 1), "e1a-approve")
	assertStatus(t, rec, http.StatusOK)
	approved := decodeApp(t, rec)
	requireEqual(t, "approved state", approved.State, StateCompleted)
	requireEqual(t, "approved revision", approved.Revision, 1)
	all := readE1aOutbox(t, s.store, reference)
	requireEqual(t, "outbox rows", len(all), len(submitted)+2)
	added := all[len(submitted):]
	assertE1aApprovalEvents(t, reference, approved.Revision, added)
}

func assertE1aApprovalEvents(t *testing.T, reference string, revision int, added []e1aOutboxRow) {
	t.Helper()
	first, second := added[0], added[1]
	requireEqual(t, "first event revision", first.revision, revision)
	requireEqual(t, "second event revision", second.revision, revision)
	requireTrue(t, "event sequences ascending", first.sequence < second.sequence)
	requireEqual(t, "event sequences consecutive", first.sequence, second.sequence-1)
	requireTrue(t, "event ids distinct non-empty", first.eventID != "" && second.eventID != "" && first.eventID != second.eventID)
	requireEqual(t, "first event type", first.eventType, outbox.EventType(ActionApproved))
	requireEqual(t, "second event type", second.eventType, outbox.EventType(ActionCompleted))
	for i, row := range added {
		assertE1aApprovalRow(t, i, reference, row)
	}
	requireEqual(t, "first previous state", first.envelope.Data.PreviousState, StateSubmitted)
	requireEqual(t, "first next state", first.envelope.Data.NextState, StateApproved)
	requireEqual(t, "second previous state", second.envelope.Data.PreviousState, StateApproved)
	requireEqual(t, "second next state", second.envelope.Data.NextState, StateCompleted)
}

func assertE1aApprovalRow(t *testing.T, index int, reference string, row e1aOutboxRow) {
	t.Helper()
	requireEqual(t, "row spec version", row.specVersion, outbox.SpecVersion)
	requireEqual(t, "row source", row.source, outbox.Source)
	requireEqual(t, "row subject", row.subject, reference)
	requireEqual(t, "row event id", row.eventID, row.envelope.ID)
	requireEqual(t, "row sequence", row.sequence, row.envelope.Sequence)
	requireEqual(t, "row revision", row.revision, row.envelope.Data.Revision)
	requireEqual(t, "envelope spec version", row.envelope.SpecVersion, outbox.SpecVersion)
	requireEqual(t, "envelope subject", row.envelope.Subject, reference)
	requireTrue(t, "row event time", row.eventTime.Equal(fixedInstant))
	requireTrue(t, "envelope time", row.envelope.Time.Equal(fixedInstant))
	requireEqual(t, "row event type", row.eventType, row.envelope.Type)
	_ = index
}

func TestE1aIllegalDraftToCompletedLeavesStateAndOutboxUnchanged(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	if _, ok := Transition(StateDraft, StateCompleted); ok {
		t.Fatal("draft to completed is listed as allowed transition")
	}
	before := readE1aOutbox(t, s.store, draft.Reference)

	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusConflict)

	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != StateDraft {
		t.Fatalf("state after illegal transition = %q, want %q", got, StateDraft)
	}
	after := readE1aOutbox(t, s.store, draft.Reference)
	if len(after) != len(before) {
		t.Fatalf("outbox rows after illegal transition = %d, want %d", len(after), len(before))
	}
	for i := range before {
		if before[i].eventID != after[i].eventID || before[i].sequence != after[i].sequence {
			t.Fatalf("outbox row %d changed after illegal transition", i)
		}
	}
}

func TestE1aFailedCommitLeavesStateAndOutboxUnchanged(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	reference := completeSubmittedIndividual(t, s)
	before := readE1aOutbox(t, s.store, reference)
	installTriggerFailure(t, s.store, "fail_e1a_approval", ActionApproved)

	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(reference), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusInternalServerError)

	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, reference); got != StateSubmitted {
		t.Fatalf("state after failed commit = %q, want %q", got, StateSubmitted)
	}
	after := readE1aOutbox(t, s.store, reference)
	if len(after) != len(before) {
		t.Fatalf("outbox rows after failed commit = %d, want %d", len(after), len(before))
	}
	for i := range before {
		if before[i].eventID != after[i].eventID || before[i].sequence != after[i].sequence {
			t.Fatalf("outbox row %d changed after failed commit", i)
		}
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, reference, ActionApproved); got != 0 {
		t.Fatalf("approval history rows after failed commit = %d, want 0", got)
	}
}

func TestE1aTransitionRollsBackOutboxWithForcedFailure(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	reference := completeSubmittedIndividual(t, s)
	before := readE1aOutbox(t, s.store, reference)

	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := s.svc.writeHistory(ctx, tx, historyInput{target: reference, revision: 1, action: ActionApproved, actor: "principal-checker-a", office: "A", previous: StateSubmitted, next: StateApproved, changed: []string{"state"}, reason: "", purpose: purposeDecision, channel: channelStaff, requestID: "req-forced"}); err != nil {
			return err
		}
		return context.Canceled
	})
	if err == nil {
		t.Fatal("WithTx = nil, want forced failure")
	}
	after := readE1aOutbox(t, s.store, reference)
	if len(after) != len(before) {
		t.Fatalf("outbox rows after forced rollback = %d, want %d", len(after), len(before))
	}
	for i := range before {
		if before[i].eventID != after[i].eventID {
			t.Fatalf("outbox row %d changed after forced rollback", i)
		}
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, reference); got != StateSubmitted {
		t.Fatalf("state after forced rollback = %q, want %q", got, StateSubmitted)
	}
}
