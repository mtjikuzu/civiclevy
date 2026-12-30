package payments

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	cancelBody   = `{"message":"refund_cancelled","refund_reference":"REF-2"}`
	approvedBody = `{"message":"refund_approved","refund_reference":"REF-2","amount":"25.50"}`
	holdBody     = `{"message":"refund_hold_released","credit_reference":"CR-2"}`
	cancelRef    = "REF-2"
)

func buildContractInstruction(t *testing.T, body string) paymentcontract.Instruction {
	t.Helper()
	out, issues, err := paymentcontract.BuildMessage([]byte(body), 2)
	if err != nil || len(issues) != 0 {
		t.Fatalf("build instruction = %+v issues=%v err=%v", out, issues, err)
	}
	in, ok := out.Payload.(paymentcontract.Instruction)
	if !ok {
		t.Fatalf("payload %T is not an instruction", out.Payload)
	}
	return in
}

func TestInstructionTransitions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, from, to string
		wantErr        bool
	}{
		{"sent to answered", InstructionStateSent, InstructionStateAnswered, false},
		{"sent to refused", InstructionStateSent, InstructionStateRefused, false},
		{"answered to refused", InstructionStateAnswered, InstructionStateRefused, true},
		{"refused to answered", InstructionStateRefused, InstructionStateAnswered, true},
		{"sent to sent", InstructionStateSent, InstructionStateSent, true},
		{"unknown from", "none", InstructionStateSent, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := transitionInstruction(tc.from, tc.to)
			if (err != nil) != tc.wantErr {
				t.Fatalf("transition %s -> %s = %v, want error %t", tc.from, tc.to, err, tc.wantErr)
			}
		})
	}
}

func TestPrepareInstructionMessageBuildsDocument(t *testing.T) {
	t.Parallel()
	in := buildContractInstruction(t, cancelBody)
	prepared, err := prepareInstructionMessage("refund_cancelled", cancelRef, in)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if prepared.message != "refund_cancelled" || prepared.reference != cancelRef ||
		prepared.subject != cancelRef || prepared.eventID != "instruction:refund_cancelled:REF-2" ||
		prepared.contentSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("prepared = %+v", prepared)
	}
}

func TestPrepareInstructionMessageRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	valid := buildContractInstruction(t, cancelBody)
	invalidPayload := buildContractInstruction(t, approvedBody)
	invalidPayload.(*paymentcontract.RefundAmount).Amount = "0"
	unknownVersion := buildContractInstruction(t, cancelBody)
	unknownVersion.Marker().SchemaVersion = 99
	cases := []struct {
		name, message, reference string
		payload                  paymentcontract.Instruction
		want                     error
	}{
		{"blank message", " ", cancelRef, valid, domain.ErrMalformedPayload},
		{"blank reference", "refund_cancelled", " ", valid, domain.ErrMalformedPayload},
		{"nil payload", "refund_cancelled", cancelRef, nil, domain.ErrMalformedPayload},
		{"unknown message", "unknown_action", cancelRef, valid, domain.ErrMalformedPayload},
		{"missing marker", "refund_cancelled", cancelRef, &paymentcontract.Refund{RefundReference: cancelRef}, domain.ErrMalformedPayload},
		{"wrong schema", "refund_hold_released", cancelRef, valid, domain.ErrMalformedPayload},
		{"invalid payload", "refund_approved", cancelRef, invalidPayload, domain.ErrMalformedPayload},
		{"unknown version", "refund_cancelled", cancelRef, unknownVersion, domain.ErrUnknownVersion},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := prepareInstructionMessage(tc.message, tc.reference, tc.payload); !errors.Is(err, tc.want) {
				t.Fatalf("prepare error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestPrepareParkedMessageCarriesFollowUp(t *testing.T) {
	t.Parallel()
	prepared, err := prepareParkedMessage(ParkedInstruction{
		Message: "refund_hold_released", Reference: "CR-2",
		Payload: buildContractInstruction(t, holdBody),
	})
	if err != nil || prepared.Message != "refund_hold_released" || prepared.Reference != "CR-2" ||
		prepared.Subject != "CR-2" || len(prepared.Data) == 0 || len(prepared.ContentSHA256) != 64 {
		t.Fatalf("prepared = %+v, %v", prepared, err)
	}
	if _, err := prepareParkedMessage(ParkedInstruction{Message: "refund_cancelled"}); err == nil {
		t.Fatal("invalid parked message accepted")
	}
}

func TestDecodeInstructionAppliedAnswer(t *testing.T) {
	t.Parallel()
	event := answerTestEvent(accountingcontract.ActionInstructionApplied, "evt-1",
		`{"schema_id":"InstructionApplied","schema_version":1,"message":"refund_cancelled","reference":"REF-2","subject":"REF-7"}`)
	answer, keep, err := decodeInstructionAnswer(event)
	if err != nil || !keep || answer.EventID != "evt-1" || answer.Outcome != InstructionStateAnswered ||
		answer.Source != Source || answer.Message != "refund_cancelled" ||
		answer.Reference != "REF-7" || answer.LedgerReference != cancelRef {
		t.Fatalf("answer = %+v keep=%t err=%v", answer, keep, err)
	}
	event.Action = ""
	answer, keep, err = decodeInstructionAnswer(event)
	if err != nil || !keep || answer.Reference != "REF-7" {
		t.Fatalf("fallback action answer = %+v keep=%t err=%v", answer, keep, err)
	}
}

func TestDecodeInstructionRefusedAnswer(t *testing.T) {
	t.Parallel()
	event := answerTestEvent(accountingcontract.ActionInstructionRefused, "evt-2",
		`{"schema_id":"InstructionRefused","schema_version":1,"source":"urn:civiclevy:payments","message":"refund_reservation_requested","reference":"REF-2","reason":"journal_lock_active"}`)
	answer, keep, err := decodeInstructionAnswer(event)
	if err != nil || !keep || answer.Outcome != InstructionStateRefused ||
		answer.Message != "refund_reservation_requested" || answer.Reference != cancelRef ||
		answer.Reason != "journal_lock_active" {
		t.Fatalf("refusal = %+v keep=%t err=%v", answer, keep, err)
	}
	otherSource := answerTestEvent(accountingcontract.ActionInstructionRefused, "evt-3",
		`{"schema_id":"InstructionRefused","schema_version":1,"source":"urn:civiclevy:filing","message":"refund_cancelled","reference":"REF-2","reason":"kind_unknown"}`)
	if answer, keep, err := decodeInstructionAnswer(otherSource); err != nil || keep ||
		answer.Reference != "" || answer.Message != "" || len(answer.InstalmentLiabilityReferences) != 0 {
		t.Fatalf("other source refusal = %+v keep=%t err=%v", answer, keep, err)
	}
}

func TestDecodeInstructionAnswerRejectsMalformedEvents(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		event delivery.Event
		want  error
	}{
		{"wrong source", delivery.Event{Source: "urn:civiclevy:payments",
			Type: accountingcontract.EventType(accountingcontract.ActionInstructionApplied)}, domain.ErrMalformedPayload},
		{"unknown action", answerTestEvent("other_answer", "evt", `{}`), domain.ErrMalformedPayload},
		{"bad json", answerTestEvent(accountingcontract.ActionInstructionApplied, "evt", `{`), domain.ErrMalformedPayload},
		{"bad refused json", answerTestEvent(accountingcontract.ActionInstructionRefused, "evt", `{`), domain.ErrMalformedPayload},
		{"missing marker", answerTestEvent(accountingcontract.ActionInstructionApplied, "evt",
			`{"message":"refund_cancelled","reference":"REF-2","subject":"REF-2"}`), domain.ErrMalformedPayload},
		{"wrong schema", answerTestEvent(accountingcontract.ActionInstructionApplied, "evt",
			`{"schema_id":"InstructionRefused","schema_version":1,"message":"refund_cancelled","reference":"REF-2","subject":"REF-2"}`), domain.ErrMalformedPayload},
		{"unknown version", answerTestEvent(accountingcontract.ActionInstructionRefused, "evt",
			`{"schema_id":"InstructionRefused","schema_version":2,"source":"urn:civiclevy:payments","message":"refund_cancelled","reference":"REF-2","reason":"kind_unknown"}`), domain.ErrUnknownVersion},
		{"incomplete applied", answerTestEvent(accountingcontract.ActionInstructionApplied, "evt",
			`{"schema_id":"InstructionApplied","schema_version":1,"message":"refund_cancelled","reference":"REF-2"}`), domain.ErrMalformedPayload},
		{"incomplete refused", answerTestEvent(accountingcontract.ActionInstructionRefused, "evt",
			`{"schema_id":"InstructionRefused","schema_version":1,"source":"urn:civiclevy:payments","message":"refund_cancelled","reference":"REF-2"}`), domain.ErrMalformedPayload},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := decodeInstructionAnswer(tc.event); !errors.Is(err, tc.want) {
				t.Fatalf("decode error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestInstructionCheckpoint(t *testing.T) {
	t.Parallel()
	if id, err := instructionCheckpoint(""); err != nil || id != 0 {
		t.Fatalf("empty checkpoint = %d, %v", id, err)
	}
	if id, err := instructionCheckpoint("42"); err != nil || id != 42 {
		t.Fatalf("checkpoint 42 = %d, %v", id, err)
	}
	for _, raw := range []string{"abc", "-1"} {
		if _, err := instructionCheckpoint(raw); err == nil {
			t.Fatalf("checkpoint %q accepted", raw)
		}
	}
}

func TestInstructionGuards(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	if err := (&AnswerConsumer{}).Consume(ctx, delivery.Event{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unconfigured consumer = %v", err)
	}
	var job InstructionAnswerAlert
	if err := job.RunDaily(ctx, ""); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unconfigured alert job = %v", err)
	}
	request := InstructionRequest{
		Message: "refund_cancelled", Reference: cancelRef,
		Payload: buildContractInstruction(t, cancelBody),
	}
	if _, err := AppendInstruction(ctx, nil, historyInstant, request); err == nil {
		t.Fatal("append without transaction accepted")
	}
	if err := ParkInstruction(ctx, nil, historyInstant, InstructionKey{}, ParkedInstruction{}); err == nil {
		t.Fatal("park without transaction accepted")
	}
	consumer := NewAnswerConsumer(&Store{}, clock.NewFixedClock(historyInstant), nil)
	if err := consumer.Consume(ctx, delivery.Event{
		Source: accountingcontract.Source,
		Action: accountingcontract.ActionInstructionApplied,
		Data:   []byte("{"),
	}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("malformed answer = %v", err)
	}
}

func TestInstructionInternalErrorGuards(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	if _, err := scanInstruction(failingScanner{}); err == nil {
		t.Fatal("scanInstruction error = nil, want error")
	}
	record := instructionRecord{Instruction: Instruction{State: InstructionStateSent}}
	if _, err := applyInstructionAnswer(ctx, nil, record, "unknown", "", historyInstant); err == nil {
		t.Fatal("invalid answer transition accepted")
	}
	if _, err := applyInstructionAnswer(ctx, nil, record, InstructionStateRefused, "", historyInstant); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("refusal without reason = %v", err)
	}
	job := InstructionAnswerAlert{}
	if _, err := job.raiseAlert(ctx, nil, JobRun{Checkpoint: "bad"}); err == nil {
		t.Fatal("invalid alert checkpoint accepted")
	}
}

type failingScanner struct{}

func (failingScanner) Scan(...any) error { return errors.New("scan failed") }

func answerTestEvent(action, id, body string) delivery.Event {
	return delivery.Event{
		ID: id, Source: accountingcontract.Source,
		Type: accountingcontract.EventType(action), Action: action,
		Data: []byte(body),
	}
}
