package filing_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestF1wAssessmentNoticePublishedOnlyAfterAcknowledgement(t *testing.T) {
	t.Parallel()
	st, opened, handoffRef, businessRef := f1uPrepareHandedOver(t)
	f1wAssertNoAssessmentNotice(t, st)

	pack := f1iPack(t)
	ackAt := f1iInstant.Add(5 * time.Second)
	ack := f1uAcknowledgement(t, handoffRef, []string{businessRef}, f1uJournalReference, ackAt)
	event := f1uAcknowledgementEvent(t, f1uAckEventID, ack, ackAt)
	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(pack).Apply))
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive acknowledgement: %v", err)
	}

	payload, raw := f1wAssessmentNoticePayload(t, st)
	want := filing.AssessmentNoticePayload{
		NoticeNumber:          "notice-000002",
		TaxpayerReference:     "taxpayer-000000001",
		RegistrationReference: f1sRegistration,
		Obligation:            "ob-1",
		ReturnType:            "vat_monthly",
		PeriodStart:           f1sPeriodStart,
		PeriodEnd:             f1sPeriodEnd,
		Return:                opened.Reference,
		Version:               1,
		DeclaredTaxDue:        f1sAmount42500,
		AssessedTaxDue:        f1sAmount42500,
		Currency:              f1sCurrency,
		DueDate:               f1sDueDate,
	}
	if payload != want {
		t.Fatalf("filing_assessment_notice payload = %+v, want %+v", payload, want)
	}
	f1wAssertAssessmentNoticeEnvelope(t, st, opened.Reference, ackAt)
	f1wAssertAssessmentNoticeSchema(t, raw)
	f1wAssertNoContactFields(t, raw)
	f1wAssertNoticeSequence(t, st, 2)

	before := f1uSnapshot(t, st)
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive repeated acknowledgement: %v", err)
	}
	if after := f1uSnapshot(t, st); after != before {
		t.Fatalf("repeated acknowledgement changed stored state: before=%s after=%s", before, after)
	}
	reissued := event
	reissued.ID = "ack-evt-f1w-2"
	if err := inbox.Receive(t.Context(), filing.Destination, reissued); err != nil {
		t.Fatalf("receive reissued acknowledgement: %v", err)
	}
	if got := f1wAssessmentNoticeEventCount(t, st); got != 1 {
		t.Fatalf("assessment notice events = %d, want 1 after redelivery", got)
	}
	f1wAssertNoticeSequence(t, st, 2)
}

func TestF1wUnmatchedAcknowledgementPublishesNoAssessmentNotice(t *testing.T) {
	t.Parallel()
	st, opened, handoffRef, _ := f1uPrepareHandedOver(t)
	pack := f1iPack(t)
	ackAt := f1iInstant.Add(5 * time.Second)
	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(pack).Apply))
	before := f1uSnapshot(t, st)
	unmatched := f1uAcknowledgementEvent(t, "ack-f1w-wrong-reference",
		f1uAcknowledgement(t, handoffRef,
			[]string{opened.Reference + "/v1/post/2"},
			f1uJournalReference, ackAt), ackAt)
	if err := inbox.Receive(t.Context(), filing.Destination, unmatched); err == nil {
		t.Fatal("unmatched acknowledgement succeeded")
	}
	if after := f1uSnapshot(t, st); after != before {
		t.Fatalf("unmatched acknowledgement changed stored state: before=%s after=%s",
			before, after)
	}
	f1wAssertNoAssessmentNotice(t, st)
	f1wAssertNoticeSequence(t, st, 1)
}

func TestF1wAssessmentNoticeEventRefusedWhenRolledBack(t *testing.T) {
	t.Parallel()
	st, _, handoffRef, businessRef := f1uPrepareHandedOver(t)
	pack := f1iPack(t)
	ackAt := f1iInstant.Add(5 * time.Second)
	ack := f1uAcknowledgement(t, handoffRef, []string{businessRef}, f1uJournalReference, ackAt)
	event := f1uAcknowledgementEvent(t, "ack-f1w-rollback", ack, ackAt)
	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(pack).Apply))
	before := f1uSnapshot(t, st)
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		applier := filing.NewHandoffAcknowledgements(pack)
		if err := applier.Apply(ctx, tx, event); err != nil {
			return err
		}
		return context.Canceled
	}); err == nil {
		t.Fatal("cancelled transaction succeeded")
	}
	if after := f1uSnapshot(t, st); after != before {
		t.Fatalf("rolled back acknowledgement changed stored state: before=%s after=%s",
			before, after)
	}
	f1wAssertNoAssessmentNotice(t, st)
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive acknowledgement after rollback: %v", err)
	}
	if got := f1wAssessmentNoticeEventCount(t, st); got != 1 {
		t.Fatalf("assessment notice events after retry = %d, want 1", got)
	}
	f1wAssertNoticeSequence(t, st, 3)
}

func f1wAssessmentNoticeEventCount(t *testing.T, st *store.Store) int64 {
	t.Helper()
	return f1sCount(t, st, `SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingAssessmentNotice))
}

func f1wAssertNoAssessmentNotice(t *testing.T, st *store.Store) {
	t.Helper()
	if got := f1wAssessmentNoticeEventCount(t, st); got != 0 {
		t.Fatalf("assessment notice events = %d, want 0 before acknowledgement", got)
	}
}

func f1wAssessmentNoticePayload(t *testing.T, st *store.Store) (filing.AssessmentNoticePayload, []byte) {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingAssessmentNotice)).Scan(&raw); err != nil {
		t.Fatalf("read filing_assessment_notice event: %v", err)
	}
	var payload filing.AssessmentNoticePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode filing_assessment_notice payload: %v", err)
	}
	return payload, raw
}

func f1wAssertAssessmentNoticeEnvelope(t *testing.T, st *store.Store,
	returnRef string, at time.Time,
) {
	t.Helper()
	var eventID, eventType, source, subject string
	var revision, sequence int
	var eventTime time.Time
	if err := st.QueryRow(t.Context(), `SELECT event_id, event_type, source, subject,
		revision, sequence, event_time FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingAssessmentNotice)).
		Scan(&eventID, &eventType, &source, &subject, &revision, &sequence,
			&eventTime); err != nil {
		t.Fatalf("read filing_assessment_notice envelope: %v", err)
	}
	wantID := "filing-assessment-notice:" + returnRef + ":v1"
	if eventID != wantID ||
		eventType != filing.EventType(filing.ActionFilingAssessmentNotice) ||
		source != filing.Source || subject != f1sRegistration || revision != 1 ||
		sequence != 6 || !eventTime.Equal(at) {
		t.Fatalf("filing_assessment_notice envelope = id=%s type=%s source=%s subject=%s rev=%d seq=%d at=%s",
			eventID, eventType, source, subject, revision, sequence,
			eventTime.Format(time.RFC3339))
	}
}

func f1wAssertAssessmentNoticeSchema(t *testing.T, raw []byte) {
	t.Helper()
	var schema struct {
		SchemaID      string `json:"schema_id"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("decode FilingAssessmentNotice schema: %v", err)
	}
	if schema.SchemaID != "FilingAssessmentNotice" || schema.SchemaVersion != 1 {
		t.Fatalf("filing_assessment_notice schema = %s/%d, want FilingAssessmentNotice/1",
			schema.SchemaID, schema.SchemaVersion)
	}
}

func f1wAssertNoContactFields(t *testing.T, raw []byte) {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatalf("decode filing_assessment_notice payload object: %v", err)
	}
	for _, forbidden := range []string{"email", "phone", "tin", "address", "addresses", "contact"} {
		if _, found := object[forbidden]; found {
			t.Errorf("filing_assessment_notice payload carries contact field %q", forbidden)
		}
	}
}

func f1wAssertNoticeSequence(t *testing.T, st *store.Store, want int64) {
	t.Helper()
	var last int64
	var called bool
	if err := st.QueryRow(t.Context(),
		`SELECT last_value, is_called FROM filing_notice_number_seq`).Scan(&last, &called); err != nil {
		t.Fatalf("read notice number sequence: %v", err)
	}
	if !called || last != want {
		t.Fatalf("notice number sequence = %d called=%v, want %d called", last, called, want)
	}
}
