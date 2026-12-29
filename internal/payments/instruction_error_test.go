package payments

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestInstructionAppendAndParkRejectInvalidRequests(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	validPayload := buildContractInstruction(t, cancelBody)
	request := InstructionRequest{
		Message: "refund_cancelled", Reference: cancelRef, Payload: validPayload,
	}
	err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var errs []error
		if _, err := AppendInstruction(ctx, tx, historyInstant, InstructionRequest{
			Message: "refund_cancelled", Reference: cancelRef,
			Payload: &paymentcontract.Refund{RefundReference: cancelRef},
		}); !errors.Is(err, domain.ErrMalformedPayload) {
			errs = append(errs, fmt.Errorf("invalid payload append = %w", err))
		}
		invalidParked := request
		invalidParked.Parked = &ParkedInstruction{Message: "refund_hold_released"}
		if _, err := AppendInstruction(ctx, tx, historyInstant, invalidParked); !errors.Is(err, domain.ErrMalformedPayload) {
			errs = append(errs, fmt.Errorf("invalid parked append = %w", err))
		}
		park := ParkedInstruction{
			Message: "refund_hold_released", Reference: holdRef,
			Payload: buildContractInstruction(t, holdBody),
		}
		if err := ParkInstruction(ctx, tx, historyInstant, InstructionKey{}, park); !errors.Is(err, domain.ErrMalformedPayload) {
			errs = append(errs, fmt.Errorf("blank parent park = %w", err))
		}
		if err := ParkInstruction(ctx, tx, historyInstant, InstructionKey{
			Message: "refund_cancelled", Reference: cancelRef,
		}, ParkedInstruction{}); !errors.Is(err, domain.ErrMalformedPayload) {
			errs = append(errs, fmt.Errorf("invalid parked park = %w", err))
		}
		return errors.Join(errs...)
	})
	if err != nil {
		t.Fatal(err)
	}
	if counts := loadInstructionCounts(ctx, t, st); counts != (instructionCounts{}) {
		t.Fatalf("rejected requests changed counts = %+v", counts)
	}
}

func TestInstructionAppendEventCollisionRollsBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	_, err := st.Exec(ctx, `INSERT INTO payments.outbox
		(event_id, specversion, event_type, source, subject, revision, sequence,
		 event_time, data, envelope)
		VALUES ($1, '1.0', 'io.civiclevy.payments.refund_cancelled', $2, $3, 0,
		 nextval('payments.outbox_sequence_seq'), $4, '{}'::jsonb, '{}'::jsonb)`,
		"instruction:refund_cancelled:REF-2", Source, cancelRef, historyInstant)
	if err != nil {
		t.Fatal(err)
	}
	err = st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := AppendInstruction(ctx, tx, historyInstant, InstructionRequest{
			Message: "refund_cancelled", Reference: cancelRef,
			Payload: buildContractInstruction(t, cancelBody),
		})
		return err
	})
	if err == nil {
		t.Fatal("colliding outbox event accepted")
	}
	if counts := loadInstructionCounts(ctx, t, st); counts != (instructionCounts{outbox: 1}) {
		t.Fatalf("collision counts = %+v", counts)
	}
}

func TestInstructionAppendAndParkPropagateCanceledContext(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	appendInstructionInTx(ctx, t, st, historyInstant, InstructionRequest{
		Message: "refund_cancelled", Reference: cancelRef,
		Payload: buildContractInstruction(t, cancelBody),
	})
	err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		canceled, cancel := context.WithCancel(ctx)
		defer cancel()
		cancel()
		_, err := AppendInstruction(canceled, tx, historyInstant, InstructionRequest{
			Message: "refund_cancelled", Reference: newCancelRef,
			Payload: buildContractInstruction(t, cancelBody),
		})
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled append = %v", err)
	}
	err = st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		canceled, cancel := context.WithCancel(ctx)
		defer cancel()
		cancel()
		return ParkInstruction(canceled, tx, historyInstant, InstructionKey{
			Message: "refund_cancelled", Reference: cancelRef,
		}, ParkedInstruction{
			Message: "refund_hold_released", Reference: holdRef,
			Payload: buildContractInstruction(t, holdBody),
		})
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled park = %v", err)
	}
	if counts := loadInstructionCounts(ctx, t, st); counts != (instructionCounts{outbox: 1, instructions: 1, history: 1}) {
		t.Fatalf("canceled requests changed counts = %+v", counts)
	}
}

func TestInstructionStoreOptimisticGuards(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	parent := appendInstructionInTx(ctx, t, st, historyInstant, InstructionRequest{
		Message: "refund_cancelled", Reference: cancelRef,
		Payload: buildContractInstruction(t, cancelBody),
	})
	prepared, err := prepareInstructionMessage("refund_cancelled", cancelRef, buildContractInstruction(t, cancelBody))
	if err != nil {
		t.Fatal(err)
	}
	stale := instructionRecord{Instruction: parent}
	stale.Revision++
	assertStoreError(ctx, t, st, "duplicate insert", func(ctx context.Context, tx pgx.Tx) error {
		_, err := insertInstruction(ctx, tx, prepared, nil, historyInstant)
		return err
	})
	assertStoreError(ctx, t, st, "stale park update", func(ctx context.Context, tx pgx.Tx) error {
		_, err := updateParkedInstruction(ctx, tx, stale, []byte(`{"message":"x"}`))
		return err
	})
	assertStoreError(ctx, t, st, "stale answer update", func(ctx context.Context, tx pgx.Tx) error {
		_, err := applyInstructionAnswer(ctx, tx, stale, InstructionStateAnswered, "", historyInstant)
		return err
	})
	assertStoreError(ctx, t, st, "stale alert update", func(ctx context.Context, tx pgx.Tx) error {
		_, err := markInstructionAlerted(ctx, tx, stale, historyInstant, 1)
		return err
	})
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	cancel()
	if _, err := readInstructions(canceled, st, ""); err == nil {
		t.Fatal("canceled instruction read accepted")
	}
}

func assertStoreError(ctx context.Context, t *testing.T, st *Store, name string,
	run func(context.Context, pgx.Tx) error,
) {
	t.Helper()
	err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return run(ctx, tx)
	})
	if err == nil {
		t.Fatalf("%s succeeded, want error", name)
	}
}

func TestAnswerConsumerRejectsBrokenParkedInstruction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, parked string
		malformed    bool
	}{
		{"wrong field type", `{"message":123}`, false},
		{"incomplete", `{"message":"refund_hold_released"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			answerErr := brokenParkedAnswer(t, tc.parked)
			if answerErr == nil || (tc.malformed && !errors.Is(answerErr, domain.ErrMalformedPayload)) {
				t.Fatalf("answer error = %v", answerErr)
			}
		})
	}
}

func brokenParkedAnswer(t *testing.T, parked string) error {
	t.Helper()
	ctx := t.Context()
	st := openHistoryStore(t)
	appendInstructionInTx(ctx, t, st, historyInstant, InstructionRequest{
		Message: "refund_cancelled", Reference: cancelRef,
		Payload: buildContractInstruction(t, cancelBody),
		Parked: &ParkedInstruction{
			Message: "refund_hold_released", Reference: holdRef,
			Payload: buildContractInstruction(t, holdBody),
		},
	})
	if _, err := st.Exec(ctx, `UPDATE payments.instruction SET parked = $2::jsonb
		WHERE reference = $1`, cancelRef, parked); err != nil {
		t.Fatal(err)
	}
	consumer := NewAnswerConsumer(st, clock.NewFixedClock(historyInstant.Add(time.Minute)), nil)
	err := consumeApplied(ctx, consumer, answerEventOne, "refund_cancelled", cancelRef)
	rows := instructionRows(ctx, t, st)
	if len(rows) != 1 || rows[0].State != InstructionStateSent {
		t.Fatalf("broken parked answer changed rows = %+v", rows)
	}
	if counts := loadInstructionCounts(ctx, t, st); counts != (instructionCounts{outbox: 1, instructions: 1, history: 1}) {
		t.Fatalf("broken parked counts = %+v", counts)
	}
	return err
}

func TestAnswerConsumerRollsBackParkedReferenceCollision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	appendInstructionInTx(ctx, t, st, historyInstant, InstructionRequest{
		Message: "refund_hold_released", Reference: holdRef,
		Payload: buildContractInstruction(t, holdBody),
	})
	appendInstructionInTx(ctx, t, st, historyInstant, InstructionRequest{
		Message: "refund_cancelled", Reference: cancelRef,
		Payload: buildContractInstruction(t, cancelBody),
		Parked: &ParkedInstruction{
			Message: "refund_hold_released", Reference: holdRef,
			Payload: buildContractInstruction(t, holdBody),
		},
	})
	consumer := NewAnswerConsumer(st, clock.NewFixedClock(historyInstant.Add(time.Minute)), nil)
	if err := consumeApplied(ctx, consumer, answerEventOne, "refund_cancelled", cancelRef); err == nil {
		t.Fatal("parked reference collision accepted")
	}
	rows := instructionRows(ctx, t, st)
	if len(rows) != 2 || instructionByReference(t, rows, cancelRef).State != InstructionStateSent {
		t.Fatalf("rows after collision = %+v", rows)
	}
	if counts := loadInstructionCounts(ctx, t, st); counts != (instructionCounts{outbox: 2, instructions: 2, history: 2}) {
		t.Fatalf("collision counts = %+v", counts)
	}
}

func TestInstructionAnswerAlertReportsActiveRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	now := time.Date(2026, 12, 29, 12, 30, 0, 0, time.UTC)
	c := clock.NewFixedClock(now)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := NewJobWorker(ctx, st, c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Start(ctx, JobInstructionAnswerAlert, now); err != nil {
		t.Fatal(err)
	}
	job := InstructionAnswerAlert{Store: st, Pack: pack, Clock: c}
	if err := job.RunDaily(ctx, "daily-active"); err == nil {
		t.Fatal("daily alert started over an active run")
	}
}

func consumeApplied(ctx context.Context, consumer *AnswerConsumer, eventID, message, reference string) error {
	body := fmt.Sprintf(`{"schema_id":"InstructionApplied","schema_version":1,"message":%q,"reference":%q,"subject":%q}`,
		message, reference, reference)
	return consumer.Consume(ctx, delivery.Event{
		ID: eventID, Source: accountingcontract.Source,
		Type:   accountingcontract.EventType(accountingcontract.ActionInstructionApplied),
		Action: accountingcontract.ActionInstructionApplied, Data: []byte(body),
	})
}
