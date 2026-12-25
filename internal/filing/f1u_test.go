package filing_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f1uJournalReference = "JRN-000001"
	f1uAckEventID       = "ack-evt-1"
)

func f1uPrepareHandedOver(t *testing.T) (http.Handler, *store.Store, filing.ReturnView,
	string, string,
) {
	t.Helper()
	handler, st := f1iHandler(t)
	opened := f1sSeedAndOpen(t, handler, st, f1sCleanDraft42500)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f1u-submit"), http.StatusCreated)
	handoffRef, businessRef := f1uHandoff(t, st)
	return handler, st, opened, handoffRef, businessRef
}

func f1uHandoff(t *testing.T, st *store.Store) (string, string) {
	t.Helper()
	var handoffRef, businessRef string
	if err := st.QueryRow(t.Context(),
		`SELECT h.reference, e.business_reference
		 FROM liability_handoff h
		 JOIN liability_handoff_entry e ON e.handoff = h.reference
		 ORDER BY h.reference, e.sequence LIMIT 1`).Scan(&handoffRef, &businessRef); err != nil {
		t.Fatalf("read handoff and entry: %v", err)
	}
	return handoffRef, businessRef
}

func f1uAcknowledgement(t *testing.T, handoffRef string, references []string,
	journal string, at time.Time,
) filing.LiabilityHandoffAcknowledged {
	t.Helper()
	payload, err := filing.BuildLiabilityHandoffAcknowledged(handoffRef, references, journal, at)
	if err != nil {
		t.Fatalf("build acknowledgement: %v", err)
	}
	return payload
}

func f1uAcknowledgementEvent(t *testing.T, id string, payload filing.LiabilityHandoffAcknowledged,
	at time.Time,
) filing.Event {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode acknowledgement: %v", err)
	}
	return filing.Event{
		ID:      id,
		Source:  filing.AccountingSource,
		Type:    filing.EventTypeLiabilityHandoffAcknowledged,
		Subject: payload.HandoffReference,
		Time:    at,
		Data:    data,
	}
}

func f1uSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(), `SELECT
		COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.reference)
		          FROM liability_handoff h), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(e)::text, ',' ORDER BY e.handoff, e.sequence)
		          FROM liability_handoff_entry e), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v."return", v.version_no)
		          FROM return_version v), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(vh)::text, ',' ORDER BY vh.id)
		          FROM return_version_history vh), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(tr)::text, ',' ORDER BY tr.reference)
		          FROM tax_return tr), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		          FROM obligation o), '') || '|' ||
		COALESCE((SELECT string_agg(event_id || ':' || event_type || ':' || data::text, ',' ORDER BY event_id)
		          FROM outbox), '') || '|' ||
		COALESCE((SELECT string_agg(source || ':' || event_id, ',' ORDER BY source, event_id)
		          FROM inbox_event), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F1u snapshot: %v", err)
	}
	return snapshot
}

func f1uAssertHandoffRow(t *testing.T, st *store.Store, handoffRef, state, journal string,
	revision int,
) {
	t.Helper()
	var gotState, gotJournal, refusal string
	var gotRevision, attempts int
	if err := st.QueryRow(t.Context(), `SELECT state, journal_reference, revision,
		refusal_reason, attempts FROM liability_handoff WHERE reference = $1`,
		handoffRef).Scan(&gotState, &gotJournal, &gotRevision, &refusal, &attempts); err != nil {
		t.Fatalf("read handoff %s: %v", handoffRef, err)
	}
	if gotState != state || gotJournal != journal || gotRevision != revision ||
		refusal != "" || attempts != 0 {
		t.Fatalf("handoff %s = state=%s journal=%q revision=%d refusal=%q attempts=%d; "+
			"want %s journal=%q revision=%d", handoffRef, gotState, gotJournal,
			gotRevision, refusal, attempts, state, journal, revision)
	}
}

func f1uAssertVersionRow(t *testing.T, st *store.Store, returnRef string, state string,
	revision, historyRows int,
) filing.ReturnVersionView {
	t.Helper()
	var gotState string
	var gotRevision int
	if err := st.QueryRow(t.Context(),
		`SELECT state, revision FROM return_version WHERE "return" = $1 AND version_no = 1`,
		returnRef).Scan(&gotState, &gotRevision); err != nil {
		t.Fatalf("read version state: %v", err)
	}
	if gotState != state || gotRevision != revision {
		t.Fatalf("version state/revision = %s/%d, want %s/%d",
			gotState, gotRevision, state, revision)
	}
	var history int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM return_version_history WHERE "return" = $1`,
		returnRef).Scan(&history); err != nil {
		t.Fatalf("count version history: %v", err)
	}
	if history != historyRows {
		t.Fatalf("version history rows = %d, want %d", history, historyRows)
	}
	return filing.ReturnVersionView{Return: returnRef, State: gotState, Revision: gotRevision}
}

func TestF1uAcknowledgementMarksVersionPostedOnce(t *testing.T) {
	t.Parallel()
	_, st, opened, handoffRef, businessRef := f1uPrepareHandedOver(t)
	pack := f1iPack(t)
	ackAt := f1iInstant.Add(5 * time.Second)
	ack := f1uAcknowledgement(t, handoffRef, []string{businessRef}, f1uJournalReference, ackAt)
	event := f1uAcknowledgementEvent(t, f1uAckEventID, ack, ackAt)
	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(pack).Apply))

	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive acknowledgement: %v", err)
	}
	f1uAssertHandoffRow(t, st, handoffRef, filing.HandoffStateAcknowledged,
		f1uJournalReference, 2)
	f1uAssertVersionRow(t, st, opened.Reference, filing.ReturnStatePosted, 4, 4)
	f1uAssertPostedHistory(t, st, opened.Reference, ackAt)
	f1uAssertPostedEvent(t, st, opened.Reference, handoffRef)
	f1uAssertPostedVersionRead(t, st, opened.Reference)

	before := f1uSnapshot(t, st)
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive repeated acknowledgement: %v", err)
	}
	if after := f1uSnapshot(t, st); after != before {
		t.Fatalf("repeated acknowledgement changed stored state: before=%s after=%s", before, after)
	}

	secondID := event
	secondID.ID = "ack-evt-2"
	if err := inbox.Receive(t.Context(), filing.Destination, secondID); err != nil {
		t.Fatalf("receive reissued acknowledgement: %v", err)
	}
	f1uAssertVersionRow(t, st, opened.Reference, filing.ReturnStatePosted, 4, 4)
	if got := f1sCount(t, st, `SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionLiabilityPosted)); got != 1 {
		t.Fatalf("liability_posted events = %d, want 1", got)
	}
	if got := f1sCount(t, st, `SELECT count(*) FROM inbox_event WHERE source = $1`,
		filing.AccountingSource); got != 2 {
		t.Fatalf("accounting inbox events = %d, want 2", got)
	}
}

func f1uAssertPostedHistory(t *testing.T, st *store.Store, returnRef string, at time.Time) {
	t.Helper()
	var sequence int
	var fromState, toState, cause, actor string
	var recordedAt time.Time
	if err := st.QueryRow(t.Context(), `SELECT sequence, from_state, to_state, cause, actor, recorded_at
		FROM return_version_history WHERE "return" = $1 AND version_no = 1
		ORDER BY sequence DESC LIMIT 1`, returnRef).
		Scan(&sequence, &fromState, &toState, &cause, &actor, &recordedAt); err != nil {
		t.Fatalf("read posted history row: %v", err)
	}
	if sequence != 4 || fromState != filing.ReturnStateHandedOver ||
		toState != filing.ReturnStatePosted || cause != "posted" ||
		actor != "accounting" || !recordedAt.Equal(at) {
		t.Fatalf("posted history = seq=%d %s->%s cause=%s actor=%s at=%s",
			sequence, fromState, toState, cause, actor, recordedAt.Format(time.RFC3339))
	}
}

func f1uAssertPostedEvent(t *testing.T, st *store.Store, returnRef, handoffRef string) {
	t.Helper()
	var eventID, eventType, source, subject, payloadJSON string
	var revision, sequence int
	var eventTime time.Time
	if err := st.QueryRow(t.Context(), `SELECT event_id, event_type, source, subject,
		revision, sequence, event_time, data::text FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionLiabilityPosted)).
		Scan(&eventID, &eventType, &source, &subject, &revision, &sequence,
			&eventTime, &payloadJSON); err != nil {
		t.Fatalf("read liability_posted event: %v", err)
	}
	if eventID != "liability-posted:"+handoffRef ||
		eventType != filing.EventType(filing.ActionLiabilityPosted) ||
		source != filing.Source || subject != f1sRegistration || revision != 1 ||
		sequence != 5 || !eventTime.Equal(f1iInstant.Add(5*time.Second)) {
		t.Fatalf("liability_posted envelope = id=%s type=%s source=%s subject=%s rev=%d seq=%d at=%s",
			eventID, eventType, source, subject, revision, sequence,
			eventTime.Format(time.RFC3339))
	}
	var payload filing.LiabilityPostedPayload
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		t.Fatalf("decode liability_posted payload: %v; body=%s", err, payloadJSON)
	}
	want := filing.LiabilityPostedPayload{
		SchemaID:         filing.SchemaLiabilityPosted,
		SchemaVersion:    filing.LiabilityHandoffSchemaVersion,
		Return:           returnRef,
		Version:          1,
		Amount:           f1sAmount42500,
		Currency:         f1sCurrency,
		JournalReference: f1uJournalReference,
	}
	if payload != want {
		t.Fatalf("liability_posted payload = %+v, want %+v", payload, want)
	}
}

func f1uAssertPostedVersionRead(t *testing.T, st *store.Store, returnRef string) {
	t.Helper()
	var state string
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT state, revision FROM return_version WHERE "return" = $1`,
		returnRef).Scan(&state, &revision); err != nil {
		t.Fatalf("read posted version: %v", err)
	}
	if state != filing.ReturnStatePosted || revision != 4 {
		t.Fatalf("posted version = %s revision %d, want posted revision 4", state, revision)
	}
	var standing int
	if err := st.QueryRow(t.Context(),
		`SELECT standing_version FROM tax_return WHERE reference = $1`,
		returnRef).Scan(&standing); err != nil {
		t.Fatalf("read standing version: %v", err)
	}
	if standing != 1 {
		t.Fatalf("standing version after posting = %d, want 1", standing)
	}
}

func TestF1uUnmatchedAcknowledgementChangesNothing(t *testing.T) {
	t.Parallel()
	_, st, opened, handoffRef, businessRef := f1uPrepareHandedOver(t)
	pack := f1iPack(t)
	ackAt := f1iInstant.Add(5 * time.Second)
	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(pack).Apply))
	before := f1uSnapshot(t, st)

	cases := []struct {
		name  string
		event filing.Event
		want  error
	}{
		{
			name: "unknown handoff",
			event: f1uAcknowledgementEvent(t, "ack-unknown-handoff", f1uAcknowledgement(
				t, "handoff-missing", []string{businessRef}, f1uJournalReference, ackAt), ackAt),
		},
		{
			name: "different business reference",
			event: f1uAcknowledgementEvent(t, "ack-wrong-reference", f1uAcknowledgement(
				t, handoffRef, []string{opened.Reference + "/v1/post/2"},
				f1uJournalReference, ackAt), ackAt),
		},
		{
			name: "missing business reference",
			event: f1uAcknowledgementEvent(t, "ack-missing-reference", f1uAcknowledgement(
				t, handoffRef, []string{opened.Reference + "/v2/post/1", businessRef},
				f1uJournalReference, ackAt), ackAt),
		},
		{
			name: "malformed payload",
			event: filing.Event{
				ID: "ack-malformed", Source: filing.AccountingSource,
				Type:    filing.EventTypeLiabilityHandoffAcknowledged,
				Subject: handoffRef, Time: ackAt, Data: json.RawMessage(`{`),
			},
			want: domain.ErrMalformedPayload,
		},
		{
			name: "unknown version",
			event: filing.Event{
				ID: "ack-version-99", Source: filing.AccountingSource,
				Type:    filing.EventTypeLiabilityHandoffAcknowledged,
				Subject: handoffRef, Time: ackAt,
				Data: readHandoffFixture(t, "liability_handoff_acknowledged_version_99.json"),
			},
			want: domain.ErrUnknownVersion,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := inbox.Receive(t.Context(), filing.Destination, tc.event)
			if err == nil {
				t.Fatal("Receive succeeded, want error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("Receive error = %v, want %v", err, tc.want)
			}
			if after := f1uSnapshot(t, st); after != before {
				t.Fatalf("%s changed stored state: before=%s after=%s", tc.name, before, after)
			}
		})
	}
}

func TestF1uRefusesAccountingEventShapeProblems(t *testing.T) {
	t.Parallel()
	_, st, _, handoffRef, businessRef := f1uPrepareHandedOver(t)
	pack := f1iPack(t)
	ackAt := f1iInstant.Add(5 * time.Second)
	ack := f1uAcknowledgement(t, handoffRef, []string{businessRef}, f1uJournalReference, ackAt)
	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(pack).Apply))
	before := f1uSnapshot(t, st)
	valid := f1uAcknowledgementEvent(t, "ack-shape", ack, ackAt)
	cases := []struct {
		name   string
		mutate func(*filing.Event)
		want   error
	}{
		{"wrong source", func(e *filing.Event) { e.Source = "urn:civiclevy:registry" },
			domain.ErrMalformedPayload},
		{"missing event id", func(e *filing.Event) { e.ID = "" },
			domain.ErrMalformedPayload},
		{"missing event time", func(e *filing.Event) { e.Time = time.Time{} },
			domain.ErrMalformedPayload},
		{"unsupported type", func(e *filing.Event) {
			e.Type = "io.civiclevy.accounting.liability_handoff_refused"
		}, domain.ErrMalformedPayload},
		{"accounting prefix wrong source", func(e *filing.Event) {
			e.Source = "urn:civiclevy:enforcement"
		}, domain.ErrMalformedPayload},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			event := valid
			tc.mutate(&event)
			err := inbox.Receive(t.Context(), filing.Destination, event)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Receive error = %v, want %v", err, tc.want)
			}
			if !strings.Contains(strings.ToLower(err.Error()), "accounting") &&
				!strings.Contains(err.Error(), "malformed") {
				t.Fatalf("Receive error = %v, want accounting shape refusal", err)
			}
			if after := f1uSnapshot(t, st); after != before {
				t.Fatalf("%s changed stored state", tc.name)
			}
		})
	}
}

func TestF1uAcknowledgementRefusalsAndRollback(t *testing.T) {
	t.Parallel()
	_, st, opened, handoffRef, businessRef := f1uPrepareHandedOver(t)
	pack := f1iPack(t)
	ackAt := f1iInstant.Add(5 * time.Second)

	if err := (*filing.HandoffAcknowledgements)(nil).Apply(t.Context(), nil, filing.Event{}); err == nil {
		t.Fatal("Apply with nil transaction succeeded")
	}
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := filing.NewHandoffAcknowledgements(nil).Apply(ctx, tx, filing.Event{}); err == nil {
			t.Fatal("Apply without pack succeeded")
		}
		if err := filing.NewHandoffAcknowledgements(pack).Apply(ctx, tx, filing.Event{
			Source: filing.AccountingSource, Type: "io.civiclevy.accounting.liability_handoff_refused",
			Data: json.RawMessage(`{}`),
		}); err == nil {
			t.Fatal("Apply of unsupported accounting event succeeded")
		}
		return nil
	}); err != nil {
		t.Fatalf("direct apply refusals: %v", err)
	}

	ack := f1uAcknowledgement(t, handoffRef, []string{businessRef}, f1uJournalReference, ackAt)
	event := f1uAcknowledgementEvent(t, "ack-pack-error", ack, ackAt)
	brokenPack := *pack
	brokenPack.FractionalDigits = 10
	brokenInbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(&brokenPack).Apply))
	before := f1uSnapshot(t, st)
	if err := brokenInbox.Receive(t.Context(), filing.Destination, event); err == nil {
		t.Fatal("acknowledgement with invalid pack scale succeeded")
	}
	if after := f1uSnapshot(t, st); after != before {
		t.Fatalf("failed posted event rolled back incompletely: before=%s after=%s", before, after)
	}

	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(pack).Apply))
	event.ID = f1uAckEventID
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("acknowledgement after rollback: %v", err)
	}
	before = f1uSnapshot(t, st)
	conflict := event
	conflict.ID = "ack-conflicting-journal"
	conflict.Data = mustJSON(t, f1uAcknowledgement(t, handoffRef, []string{businessRef},
		"JRN-000002", ackAt))
	if err := inbox.Receive(t.Context(), filing.Destination, conflict); err == nil {
		t.Fatal("conflicting acknowledgement journal succeeded")
	}
	if after := f1uSnapshot(t, st); after != before {
		t.Fatalf("conflicting acknowledgement changed stored state")
	}

	f1uInsertHandoff(t, st, opened.Reference, "handoff-missing-version", "requested", "",
		2, opened.Reference+"/v2/post/1")
	before = f1uSnapshot(t, st)
	missingVersion := f1uAcknowledgementEvent(t, "ack-missing-version",
		f1uAcknowledgement(t, "handoff-missing-version",
			[]string{opened.Reference + "/v2/post/1"}, f1uJournalReference, ackAt), ackAt)
	if err := inbox.Receive(t.Context(), filing.Destination, missingVersion); err == nil {
		t.Fatal("acknowledgement for missing return version succeeded")
	}
	if after := f1uSnapshot(t, st); after != before {
		t.Fatalf("missing-version acknowledgement changed stored state")
	}

	if _, err := st.Exec(t.Context(), `UPDATE liability_handoff
		SET state = 'refused', refusal_reason = 'account_closed'
		WHERE reference = 'handoff-missing-version'`); err != nil {
		t.Fatalf("mark handoff refused: %v", err)
	}
	before = f1uSnapshot(t, st)
	if err := inbox.Receive(t.Context(), filing.Destination, missingVersion); err == nil {
		t.Fatal("acknowledgement for refused handoff succeeded")
	}
	if after := f1uSnapshot(t, st); after != before {
		t.Fatalf("refused-handoff acknowledgement changed stored state")
	}

	if _, err := st.Exec(t.Context(), `INSERT INTO liability_handoff
		(reference, "return", registration_reference, cause, state, revision)
		VALUES ('handoff-reverse-only', $1, $2, 'cancel', 'requested', 1)`,
		opened.Reference, f1sRegistration); err != nil {
		t.Fatalf("insert reverse-only handoff: %v", err)
	}
	if _, err := st.Exec(t.Context(), `INSERT INTO liability_handoff_entry
		(handoff, sequence, kind, business_reference, version_no, amount, currency, reverses)
		VALUES ('handoff-reverse-only', 1, 'reverse', $1, 1, 4250000, $2, $3)`,
		opened.Reference+"/v1/reverse/1", f1sCurrency, businessRef); err != nil {
		t.Fatalf("insert reverse-only handoff entry: %v", err)
	}
	before = f1uSnapshot(t, st)
	reverseOnly := f1uAcknowledgementEvent(t, "ack-reverse-only",
		f1uAcknowledgement(t, "handoff-reverse-only",
			[]string{opened.Reference + "/v1/reverse/1"}, f1uJournalReference, ackAt), ackAt)
	if err := inbox.Receive(t.Context(), filing.Destination, reverseOnly); err == nil {
		t.Fatal("acknowledgement for reverse-only handoff succeeded")
	}
	if after := f1uSnapshot(t, st); after != before {
		t.Fatalf("reverse-only acknowledgement changed stored state")
	}
}

func f1uInsertHandoff(t *testing.T, st *store.Store, returnRef, handoffRef, state,
	refusalReason string, versionNo int, businessRef string,
) {
	t.Helper()
	if _, err := st.Exec(t.Context(), `INSERT INTO liability_handoff
		(reference, "return", registration_reference, cause, state, refusal_reason, revision)
		VALUES ($1, $2, $3, 'first_posting', $4, $5, 1)`,
		handoffRef, returnRef, f1sRegistration, state, refusalReason); err != nil {
		t.Fatalf("insert handoff %s: %v", handoffRef, err)
	}
	if _, err := st.Exec(t.Context(), `INSERT INTO liability_handoff_entry
		(handoff, sequence, kind, business_reference, version_no, amount, currency, reverses)
		VALUES ($1, 1, 'post', $2, $3, 4250000, $4, '')`,
		handoffRef, businessRef, versionNo, f1sCurrency); err != nil {
		t.Fatalf("insert handoff entry %s: %v", handoffRef, err)
	}
}

func mustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode JSON: %v", err)
	}
	return raw
}
