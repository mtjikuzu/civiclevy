package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	newCancelRef   = "REF-3"
	holdRef        = "CR-2"
	answerEventOne = "ans-1"
	answerEventTwo = "ans-2"
)

type instructionCounts struct {
	outbox, instructions, history int
}

func loadInstructionCounts(ctx context.Context, t *testing.T, st *Store) instructionCounts {
	t.Helper()
	var counts instructionCounts
	err := st.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM payments.outbox),
		(SELECT count(*) FROM payments.instruction),
		(SELECT count(*) FROM core.history_record WHERE target_kind = $1)`,
		instructionTargetKind).Scan(&counts.outbox, &counts.instructions, &counts.history)
	if err != nil {
		t.Fatal(err)
	}
	return counts
}

func appendInstructionInTx(ctx context.Context, t *testing.T, st *Store,
	at time.Time, request InstructionRequest,
) Instruction {
	t.Helper()
	var record Instruction
	err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		record, err = AppendInstruction(ctx, tx, at, request)
		return err
	})
	if err != nil {
		t.Fatalf("append instruction: %v", err)
	}
	return record
}

func instructionRows(ctx context.Context, t *testing.T, st *Store) []Instruction {
	t.Helper()
	rows, err := readInstructions(ctx, st, "")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func instructionByReference(t *testing.T, rows []Instruction, reference string) Instruction {
	t.Helper()
	for _, row := range rows {
		if row.Reference == reference {
			return row
		}
	}
	t.Fatalf("instruction %q not found in %+v", reference, rows)
	return Instruction{}
}

func instructionHistoryEntries(ctx context.Context, t *testing.T, st *Store, target string) []audit.HistoryEntry {
	t.Helper()
	entries, err := audit.ReadHistory(ctx, st, target)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func consumeAnswer(ctx context.Context, t *testing.T, consumer *AnswerConsumer,
	eventID, action, body string,
) {
	t.Helper()
	err := consumer.Consume(ctx, delivery.Event{
		ID: eventID, Source: accountingcontract.Source,
		Type: accountingcontract.EventType(action), Action: action, Data: []byte(body),
	})
	if err != nil {
		t.Fatalf("consume answer %s: %v", eventID, err)
	}
}

func TestAppendInstructionWritesOutboxRowAndHistory(t *testing.T) {
	t.Parallel()
	ctx := officerContext(t)
	st := openHistoryStore(t)
	at := historyInstant
	request := InstructionRequest{
		Message: "refund_cancelled", Reference: cancelRef,
		Payload: buildContractInstruction(t, cancelBody),
	}
	row := appendInstructionInTx(ctx, t, st, at, request)
	if row.ID <= 0 || row.Source != Source || row.Message != request.Message ||
		row.Reference != cancelRef || row.State != InstructionStateSent ||
		len(row.ContentSHA256) != 64 || !row.SentAt.Equal(at) || row.Revision != 1 {
		t.Fatalf("instruction row = %+v", row)
	}
	counts := loadInstructionCounts(ctx, t, st)
	if counts != (instructionCounts{outbox: 1, instructions: 1, history: 1}) {
		t.Fatalf("counts = %+v", counts)
	}
	var eventID, eventType, source, subject string
	err := st.QueryRow(ctx, `SELECT event_id, event_type, source, subject, data->>'schema_id'
		FROM payments.outbox`).Scan(&eventID, &eventType, &source, &subject, new(string))
	if err != nil || eventID != "instruction:refund_cancelled:REF-2" ||
		eventType != "io.civiclevy.payments.refund_cancelled" || source != Source ||
		subject != cancelRef {
		t.Fatalf("outbox event = %s/%s/%s/%s, %v", eventID, eventType, source, subject, err)
	}
	entries := instructionHistoryEntries(ctx, t, st, instructionTarget(request.Message, cancelRef))
	if len(entries) != 1 || entries[0].Action != instructionSentAction ||
		entries[0].NextState != InstructionStateSent || entries[0].Actor != testOfficerID ||
		entries[0].Metadata[MetadataRole] != RolePaymentsOfficer ||
		entries[0].Metadata[MetadataBeforeSHA256] != digestOf("null") {
		t.Fatalf("history entries = %+v", entries)
	}
}

func TestAppendInstructionIsIdempotentAndConflicts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	at := historyInstant
	request := InstructionRequest{
		Message: "refund_approved", Reference: cancelRef,
		Payload: buildContractInstruction(t, approvedBody),
	}
	first := appendInstructionInTx(ctx, t, st, at, request)
	second := appendInstructionInTx(ctx, t, st, at, request)
	if first.ID != second.ID || first.Revision != 1 {
		t.Fatalf("repeated instruction = %+v, %+v", first, second)
	}
	if counts := loadInstructionCounts(ctx, t, st); counts.outbox != 1 || counts.instructions != 1 {
		t.Fatalf("counts after repeat = %+v", counts)
	}
	changed := buildContractInstruction(t, approvedBody)
	changed.(*paymentcontract.RefundAmount).Amount = "30.00"
	request.Payload = changed
	err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := AppendInstruction(ctx, tx, at, request)
		return err
	})
	if err == nil {
		t.Fatal("changed instruction content was accepted")
	}
}

func TestAppendInstructionRollsBackWithCallerTransaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	request := InstructionRequest{
		Message: "refund_cancelled", Reference: cancelRef,
		Payload: buildContractInstruction(t, cancelBody),
	}
	failure := errors.New("caller state change failed")
	err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := AppendInstruction(ctx, tx, historyInstant, request); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("transaction error = %v", err)
	}
	if counts := loadInstructionCounts(ctx, t, st); counts != (instructionCounts{}) {
		t.Fatalf("rolled back counts = %+v", counts)
	}
}

func TestAnswerConsumerMarksAppliedOnceAndAppendsParkedMessage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	sentAt := historyInstant
	answerAt := sentAt.Add(time.Minute)
	parent := appendInstructionInTx(ctx, t, st, sentAt, InstructionRequest{
		Message: "refund_cancelled", Reference: cancelRef,
		Payload: buildContractInstruction(t, cancelBody),
		Parked: &ParkedInstruction{
			Message: "refund_hold_released", Reference: holdRef,
			Payload: buildContractInstruction(t, holdBody),
		},
	})
	if counts := loadInstructionCounts(ctx, t, st); counts != (instructionCounts{outbox: 1, instructions: 1, history: 1}) {
		t.Fatalf("counts before answer = %+v", counts)
	}
	var calls int
	var answer InstructionAnswer
	handlers := map[string]InstructionAnswerHandler{
		"refund_cancelled": func(_ context.Context, _ pgx.Tx, got InstructionAnswer) error {
			calls++
			answer = got
			return nil
		},
	}
	consumer := NewAnswerConsumer(st, clock.NewFixedClock(answerAt), handlers)
	body := `{"schema_id":"InstructionApplied","schema_version":1,"message":"refund_cancelled","reference":"REF-2","subject":"REF-2"}`
	consumeAnswer(ctx, t, consumer, answerEventOne, accountingcontract.ActionInstructionApplied, body)
	consumeAnswer(ctx, t, consumer, answerEventTwo, accountingcontract.ActionInstructionApplied, body)
	if calls != 1 || answer.EventID != answerEventOne || answer.Outcome != InstructionStateAnswered ||
		answer.Reference != cancelRef || answer.LedgerReference != cancelRef || answer.Message != "refund_cancelled" {
		t.Fatalf("handler calls=%d answer=%+v", calls, answer)
	}
	rows := instructionRows(ctx, t, st)
	updated := instructionByReference(t, rows, cancelRef)
	parked := instructionByReference(t, rows, holdRef)
	if updated.ID != parent.ID || updated.State != InstructionStateAnswered ||
		updated.AnsweredAt == nil || !updated.AnsweredAt.Equal(answerAt) || updated.Revision != 2 {
		t.Fatalf("answered instruction = %+v", updated)
	}
	if parked.State != InstructionStateSent || parked.Message != "refund_hold_released" ||
		!parked.SentAt.Equal(answerAt) || parked.Revision != 1 {
		t.Fatalf("parked instruction = %+v", parked)
	}
	counts := loadInstructionCounts(ctx, t, st)
	if counts != (instructionCounts{outbox: 2, instructions: 2, history: 3}) {
		t.Fatalf("counts after answer = %+v", counts)
	}
	assertParkedOutboxOnce(ctx, t, st)
}

func assertParkedOutboxOnce(ctx context.Context, t *testing.T, st *Store) {
	t.Helper()
	var count int
	err := st.QueryRow(ctx, `SELECT count(*) FROM payments.outbox
		WHERE event_type = 'io.civiclevy.payments.refund_hold_released' AND subject = $1`, holdRef).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("parked outbox count = %d, %v", count, err)
	}
}

func TestAnswerConsumerMarksRefusedWithReason(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	sentAt := historyInstant
	answerAt := sentAt.Add(time.Minute)
	appendInstructionInTx(ctx, t, st, sentAt, InstructionRequest{
		Message: "refund_reservation_requested", Reference: newCancelRef,
		Payload: buildContractInstruction(t,
			`{"message":"refund_reservation_requested","refund_reference":"REF-3","account_reference":"ACC-1","amount":"25.50"}`),
		Parked: &ParkedInstruction{
			Message: "refund_hold_released", Reference: holdRef,
			Payload: buildContractInstruction(t, holdBody),
		},
	})
	var answer InstructionAnswer
	handlers := map[string]InstructionAnswerHandler{
		"refund_reservation_requested": func(_ context.Context, _ pgx.Tx, got InstructionAnswer) error {
			answer = got
			return nil
		},
	}
	consumer := NewAnswerConsumer(st, clock.NewFixedClock(answerAt), handlers)
	consumeAnswer(ctx, t, consumer, answerEventOne, accountingcontract.ActionInstructionRefused,
		`{"schema_id":"InstructionRefused","schema_version":1,"source":"urn:civiclevy:payments","message":"refund_reservation_requested","reference":"REF-3","reason":"journal_lock_active"}`)
	row := instructionByReference(t, instructionRows(ctx, t, st), newCancelRef)
	if row.State != InstructionStateRefused || row.Reason != "journal_lock_active" ||
		row.RefusedAt == nil || !row.RefusedAt.Equal(answerAt) || row.AnsweredAt != nil || row.Revision != 2 {
		t.Fatalf("refused instruction = %+v", row)
	}
	if answer.Outcome != InstructionStateRefused || answer.Reason != "journal_lock_active" ||
		answer.Reference != newCancelRef {
		t.Fatalf("refusal handler answer = %+v", answer)
	}
	rows := instructionRows(ctx, t, st)
	if len(rows) != 1 || rows[0].ID != row.ID {
		t.Fatalf("parked instruction appeared after refusal: %+v", rows)
	}
	if counts := loadInstructionCounts(ctx, t, st); counts.outbox != 1 || counts.instructions != 1 {
		t.Fatalf("counts after refusal = %+v", counts)
	}
	if filtered, err := readInstructions(ctx, st, InstructionStateRefused); err != nil || len(filtered) != 1 ||
		filtered[0].ID != row.ID {
		t.Fatalf("refused filter = %+v, %v", filtered, err)
	}
}

func TestParkInstructionHoldsFollowUpUntilAnswer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	sentAt := historyInstant
	appendInstructionInTx(ctx, t, st, sentAt, InstructionRequest{
		Message: "refund_cancelled", Reference: cancelRef,
		Payload: buildContractInstruction(t, cancelBody),
	})
	park := ParkedInstruction{
		Message: "refund_hold_released", Reference: holdRef,
		Payload: buildContractInstruction(t, holdBody),
	}
	err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return ParkInstruction(ctx, tx, sentAt, InstructionKey{
			Message: "refund_cancelled", Reference: cancelRef,
		}, park)
	})
	if err != nil {
		t.Fatal(err)
	}
	if counts := loadInstructionCounts(ctx, t, st); counts.outbox != 1 || counts.instructions != 1 {
		t.Fatalf("counts before answer = %+v", counts)
	}
	consumer := NewAnswerConsumer(st, clock.NewFixedClock(sentAt.Add(time.Minute)), nil)
	consumeAnswer(ctx, t, consumer, answerEventOne, accountingcontract.ActionInstructionApplied,
		`{"schema_id":"InstructionApplied","schema_version":1,"message":"refund_cancelled","reference":"REF-2","subject":"REF-2"}`)
	rows := instructionRows(ctx, t, st)
	if len(rows) != 2 || instructionByReference(t, rows, holdRef).State != InstructionStateSent {
		t.Fatalf("rows after answer = %+v", rows)
	}
	if counts := loadInstructionCounts(ctx, t, st); counts.outbox != 2 {
		t.Fatalf("counts after answer = %+v", counts)
	}
	err = st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return ParkInstruction(ctx, tx, sentAt, InstructionKey{
			Message: "refund_cancelled", Reference: cancelRef,
		}, park)
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("parking after answer = %v", err)
	}
	err = st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return ParkInstruction(ctx, tx, sentAt, InstructionKey{
			Message: "refund_cancelled", Reference: "REF-MISSING",
		}, park)
	})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("parking unknown parent = %v", err)
	}
}

func TestAnswerConsumerDropsUnknownReference(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	consumer := NewAnswerConsumer(st, clock.NewFixedClock(historyInstant), nil)
	consumeAnswer(ctx, t, consumer, answerEventOne, accountingcontract.ActionInstructionApplied,
		`{"schema_id":"InstructionApplied","schema_version":1,"message":"refund_cancelled","reference":"REF-UNKNOWN","subject":"REF-UNKNOWN"}`)
	consumeAnswer(ctx, t, consumer, answerEventTwo, accountingcontract.ActionInstructionRefused,
		`{"schema_id":"InstructionRefused","schema_version":1,"source":"urn:civiclevy:payments","message":"refund_cancelled","reference":"REF-UNKNOWN","reason":"kind_unknown"}`)
	if counts := loadInstructionCounts(ctx, t, st); counts != (instructionCounts{}) {
		t.Fatalf("unknown answer changed counts = %+v", counts)
	}
}

func TestInstructionAnswerAlertMarksOverdueOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	now := time.Date(2026, 12, 29, 12, 30, 0, 0, time.UTC)
	c := clock.NewFixedClock(now)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.InstructionAnswerMinutes = 60
	overdueAt := now.Add(-90 * time.Minute)
	appendInstructionInTx(ctx, t, st, overdueAt, InstructionRequest{
		Message: "refund_cancelled", Reference: cancelRef,
		Payload: buildContractInstruction(t, cancelBody),
	})
	freshAt := now.Add(-30 * time.Minute)
	appendInstructionInTx(ctx, t, st, freshAt, InstructionRequest{
		Message: "refund_cancelled", Reference: newCancelRef,
		Payload: buildContractInstruction(t, cancelBody),
	})
	job := InstructionAnswerAlert{Store: st, Pack: pack, Clock: c}
	if err := job.RunDaily(ctx, "daily-1"); err != nil {
		t.Fatal(err)
	}
	assertAlertedOverdue(ctx, t, st, now)
	if err := job.RunDaily(ctx, "daily-2"); err != nil {
		t.Fatal(err)
	}
	assertAlertedOverdue(ctx, t, st, now)
	entries := instructionHistoryEntries(ctx, t, st, instructionTarget("refund_cancelled", cancelRef))
	alerts := 0
	for _, entry := range entries {
		if entry.Action == instructionAlertAction {
			alerts++
			if entry.Metadata[MetadataJobRun] == "" {
				t.Fatalf("alert history has no job run: %+v", entry)
			}
		}
	}
	if alerts != 1 {
		t.Fatalf("alert history count = %d, entries=%+v", alerts, entries)
	}
}

func assertAlertedOverdue(ctx context.Context, t *testing.T, st *Store, now time.Time) {
	t.Helper()
	rows := instructionRows(ctx, t, st)
	overdue := instructionByReference(t, rows, cancelRef)
	fresh := instructionByReference(t, rows, newCancelRef)
	if overdue.AlertedAt == nil || !overdue.AlertedAt.Equal(now) || overdue.Revision != 2 {
		t.Fatalf("overdue instruction = %+v", overdue)
	}
	if fresh.AlertedAt != nil || fresh.Revision != 1 {
		t.Fatalf("fresh instruction = %+v", fresh)
	}
}

func TestInstructionReadFiltersByStateAndAudits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	now := historyInstant
	appendInstructionInTx(ctx, t, st, now, InstructionRequest{
		Message: "refund_cancelled", Reference: cancelRef,
		Payload: buildContractInstruction(t, cancelBody),
	})
	appendInstructionInTx(ctx, t, st, now.Add(time.Second), InstructionRequest{
		Message: "refund_cancelled", Reference: newCancelRef,
		Payload: buildContractInstruction(t, cancelBody),
	})
	consumer := NewAnswerConsumer(st, clock.NewFixedClock(now.Add(2*time.Second)), nil)
	consumeAnswer(ctx, t, consumer, answerEventOne, accountingcontract.ActionInstructionApplied,
		`{"schema_id":"InstructionApplied","schema_version":1,"message":"refund_cancelled","reference":"REF-3","subject":"REF-3"}`)
	handler := NewInstructionHandler(st, clock.NewFixedClock(now))
	paymentJobResponse(ctx, t, handler, http.MethodGet, InstructionsPath, "", http.StatusUnauthorized)
	body := paymentJobResponse(ctx, t, handler, http.MethodGet, InstructionsPath, auth.RoleApplicant, http.StatusForbidden)
	if !strings.Contains(body, "role_missing") {
		t.Fatalf("forbidden body = %s", body)
	}
	assertInstructionList(ctx, t, handler, InstructionStateSent, cancelRef)
	assertInstructionList(ctx, t, handler, InstructionStateAnswered, newCancelRef)
	assertInstructionList(ctx, t, handler, InstructionStateRefused, "")
	assertInstructionListAll(ctx, t, handler)
	assertInstructionRequestErrors(ctx, t, handler)
	assertInstructionReadAudit(ctx, t, st)
}

func assertInstructionList(ctx context.Context, t *testing.T, handler http.Handler,
	state, wantRef string,
) {
	t.Helper()
	path := InstructionsPath
	if state != "" {
		path += "?state=" + state
	}
	body := paymentJobResponse(ctx, t, handler, http.MethodGet, path, RolePaymentsOfficer, http.StatusOK)
	var items []Instruction
	if err := json.Unmarshal([]byte(body), &items); err != nil {
		t.Fatal(err)
	}
	want := 0
	if wantRef != "" {
		want = 1
	}
	if len(items) != want || (want == 1 && items[0].Reference != wantRef) {
		t.Fatalf("state %q items = %+v", state, items)
	}
}

func assertInstructionListAll(ctx context.Context, t *testing.T, handler http.Handler) {
	t.Helper()
	body := paymentJobResponse(ctx, t, handler, http.MethodGet, InstructionsPath, RoleRefundApprover, http.StatusOK)
	var items []Instruction
	if err := json.Unmarshal([]byte(body), &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Reference != newCancelRef || items[1].Reference != cancelRef {
		t.Fatalf("all instructions = %+v", items)
	}
}

func assertInstructionRequestErrors(ctx context.Context, t *testing.T, handler http.Handler) {
	t.Helper()
	body := paymentJobResponse(ctx, t, handler, http.MethodGet, InstructionsPath+"?state=unknown",
		RolePaymentsOfficer, http.StatusUnprocessableEntity)
	if !strings.Contains(body, "/state") {
		t.Fatalf("invalid state body = %s", body)
	}
	paymentJobResponse(ctx, t, handler, http.MethodPost, InstructionsPath, RolePaymentsOfficer, http.StatusMethodNotAllowed)
	paymentJobResponse(ctx, t, handler, http.MethodGet, InstructionsPath+"/extra", RolePaymentsOfficer, http.StatusNotFound)
	unavailable := NewInstructionHandler(nil, clock.NewFixedClock(historyInstant))
	paymentJobResponse(ctx, t, unavailable, http.MethodGet, InstructionsPath, RolePaymentsOfficer, http.StatusServiceUnavailable)
}

func assertInstructionReadAudit(ctx context.Context, t *testing.T, st *Store) {
	t.Helper()
	var denied, success int
	err := st.QueryRow(ctx, `SELECT count(*) FILTER (WHERE outcome='denied'),
		count(*) FILTER (WHERE outcome='success') FROM core.audit_record
		WHERE actor = $1 AND request_id = $2 AND target_kind = $3`,
		"reader", "payment-job-read", instructionTargetKind).Scan(&denied, &success)
	if err != nil || denied != 1 || success != 4 {
		t.Fatalf("audit denied=%d success=%d err=%v", denied, success, err)
	}
}
