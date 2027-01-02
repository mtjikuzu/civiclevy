package accounting

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestRealHandoffRefusalReasons(t *testing.T) {
	t.Parallel()
	reasons := HandoffRefusalReasons()
	if !slices.IsSorted(reasons) || slices.Contains(reasons, "") {
		t.Fatalf("real handoff refusal reasons = %q, want sorted non-empty", reasons)
	}
	seen := map[string]bool{}
	for _, reason := range reasons {
		if seen[reason] {
			t.Fatalf("real handoff refusal reason %q repeated", reason)
		}
		seen[reason] = true
	}
	for _, want := range []string{
		handoffRefusalAmountScaleInvalid, handoffRefusalHandoffReference,
		handoffRefusalPeriodInvalid, handoffRefusalTaxTypeUnknown,
		ErrBusinessReferenceConflict.Error(), ErrCurrencyNotLedgerCurrency.Error(),
		errReversalAlreadyApplied.Error(), errReversalTargetNotPosted.Error(),
	} {
		if !seen[want] {
			t.Errorf("real handoff refusal reasons missing %q", want)
		}
	}
}

func (f assessmentFixture) receiver() HandoffReceiver {
	return HandoffReceiver{Store: f.store, Intake: HandoffIntake{Pack: f.Pack, Clock: f.Clock}, Service: f.service}
}

func requestedEvent(t *testing.T, payload acctest.Payload) delivery.Event {
	t.Helper()
	return delivery.Event{Source: handoffSource, Type: handoffRequestedType, Data: handoffJSON(t, payload)}
}

func TestHandoffReceiverRejectsMisdirectedEvents(t *testing.T) {
	t.Parallel()
	var receiver HandoffReceiver
	event := delivery.Event{Source: handoffSource, Type: handoffRequestedType}
	if err := receiver.SendEvent(t.Context(), "elsewhere", event); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("wrong destination: %v", err)
	}
	event.Source = "elsewhere"
	if err := receiver.SendEvent(t.Context(), handoffDestination, event); !errors.Is(err, ErrSourceNotAuthorised) {
		t.Fatalf("wrong source: %v", err)
	}
	event.Source, event.Type = handoffSource, "other"
	if err := receiver.SendEvent(t.Context(), handoffDestination, event); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("wrong type: %v", err)
	}
}

func TestHandoffReceiverRetriesUnchangedAfterRefusal(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	r := f.receiver()
	payload := f.Handoff("RETRY", 123)
	first := payload["entries"].([]acctest.Payload)[0]
	second := maps.Clone(first)
	second["business_reference"] = "RETRY/v1/post/2"
	payload["entries"] = []acctest.Payload{second, first}
	event := requestedEvent(t, payload)
	// The receiver initially has the wrong currency configured.
	currency := f.Pack.Currency
	f.Pack.Currency = "other"
	if err := r.SendEvent(t.Context(), handoffDestination, event); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT NOT EXISTS (SELECT FROM instruction)
		AND NOT EXISTS (SELECT FROM ledger_journal)
		AND data->>'schema_id'='LiabilityHandoffRefused' AND data->>'schema_version'='1'
		AND data->>'handoff_reference'=subject AND subject='HO-RETRY'
		AND data->>'reason'='currency_not_ledger_currency'
		FROM outbox WHERE event_type='io.civiclevy.accounting.liability_handoff_refused'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("refusal without posting = %t, %v", ok, err)
	}
	f.Pack.Currency = currency
	if err := r.SendEvent(t.Context(), handoffDestination, event); err != nil {
		t.Fatal(err)
	}
	err = f.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM instruction_refusal)=1
		AND (SELECT count(*) FROM instruction)=1 AND (SELECT count(*) FROM ledger_journal)=1
		AND (SELECT count(*) FROM ledger_entry)=2
		AND data->'business_references'='["RETRY/v1/post/2","RETRY/v1/post/1"]'::jsonb
		FROM outbox WHERE data->>'schema_id'='LiabilityHandoffAcknowledged'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("applied after refusal = %t, %v", ok, err)
	}
}

func TestHandoffReceiverRefusesBusinessConflictWithoutProvisionalWrites(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.post(t, f.Handoff("FIRST", 100))
	payload := f.Handoff("FIRST", 101)
	payload["handoff_reference"], payload["registration_reference"] = "NEW", "OTHER"
	if err := f.receiver().SendEvent(t.Context(), handoffDestination, requestedEvent(t, payload)); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM taxpayer_account)=1
		AND (SELECT count(*) FROM liability)=1 AND (SELECT count(*) FROM ledger_journal)=1
		AND (SELECT count(*) FROM instruction)=1 AND r.reason=$1
		FROM instruction_refusal r JOIN outbox o ON o.subject=r.reference
		WHERE r.reference='NEW' AND o.data->>'reason'=r.reason`, ErrBusinessReferenceConflict.Error()).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("conflict rollback and refusal = %t, %v", ok, err)
	}
}

func TestHandoffReplyFailureRollsBackJournal(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	ctx := t.Context()
	if _, err := f.store.Exec(ctx, `RESET ROLE;
		ALTER TABLE accounting.outbox ADD CONSTRAINT fail_ack CHECK (data->>'schema_id'<>'LiabilityHandoffAcknowledged');
		SET ROLE civiclevy_accounting_runtime`); err != nil {
		t.Fatal(err)
	}
	if err := f.receiver().SendEvent(ctx, handoffDestination, requestedEvent(t, nil)); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("malformed request returned %v", err)
	}
	event := requestedEvent(t, f.Handoff("FAIL", 100))
	if err := f.receiver().SendEvent(ctx, handoffDestination, event); err == nil || !strings.Contains(err.Error(), "fail_ack") {
		t.Fatalf("acknowledgement insert returned %v", err)
	}
	var empty bool
	err := f.store.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM ledger_journal)
		AND NOT EXISTS (SELECT FROM instruction) AND NOT EXISTS (SELECT FROM outbox)
		AND NOT EXISTS (SELECT FROM instruction_refusal)`).Scan(&empty)
	if err != nil || !empty {
		t.Fatalf("rollback = %t, %v", empty, err)
	}
}

func TestDeliveryHandoffNeedsMatchingJournal(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	ctx := t.Context()
	payload := f.Handoff("SCOPE", 100)
	if err := f.receiver().SendEvent(ctx, handoffDestination, requestedEvent(t, payload)); err != nil {
		t.Fatal(err)
	}
	links, err := DeliveryHandoffs(ctx, f.store, "HO-SCOPE", "")
	if err != nil || len(links) != 1 {
		t.Fatalf("handoff links = %v, %v", links, err)
	}
	for id, ref := range links {
		if ref != "HO-SCOPE" {
			t.Fatalf("unexpected handoff %s", ref)
		}
		owners, err := DeliverySubjects(ctx, f.store, "", id)
		if err != nil || len(owners) != 0 {
			t.Fatalf("reply treated as direct account event: %+v, %v", owners, err)
		}
	}
	if _, err := f.store.Exec(ctx, `INSERT INTO accounting.outbox
		(event_id,specversion,event_type,source,subject,revision,sequence,event_time,data,envelope)
		SELECT 'wrong-journal',specversion,event_type,source,subject,revision,nextval('outbox_sequence_seq'),event_time,
		       data || '{"journal_reference":"JRN-999999"}',envelope FROM accounting.outbox WHERE subject='HO-SCOPE'`); err != nil {
		t.Fatal(err)
	}
	if links, err := DeliveryHandoffs(ctx, f.store, "", "wrong-journal"); err != nil || len(links) != 0 {
		t.Fatalf("conflicting journal: %+v, %v", links, err)
	}
}

func TestDeliveryLookupPropagatesUnavailableSource(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := DeliverySubjects(ctx, f.store, "", "event"); err == nil {
		t.Fatal("unavailable account lookup succeeded")
	}
	if _, err := DeliveryHandoffs(ctx, f.store, "", "event"); err == nil {
		t.Fatal("unavailable handoff lookup succeeded")
	}
}

func TestHandoffRedeliveryAfterReceiverCommit(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	event := requestedEvent(t, f.Handoff("CRASH", 100))
	event.ID = "liability-handoff-requested:HO-CRASH"
	// The dispatcher died before acknowledging the first delivery. A
	// deliberate Filing retry, in contrast, has its own event identity.
	for _, id := range []string{event.ID, event.ID, event.ID + ":retry:1"} {
		event.ID = id
		if err := f.receiver().SendEvent(t.Context(), handoffDestination, event); err != nil {
			t.Fatal(err)
		}
	}
	var replies, journals int
	err := f.store.QueryRow(t.Context(), `SELECT count(*), (SELECT count(*) FROM ledger_journal)
		FROM outbox WHERE subject='HO-CRASH'`).Scan(&replies, &journals)
	if err != nil || replies != 2 || journals != 1 {
		t.Fatalf("replies=%d journals=%d error=%v", replies, journals, err)
	}
}
