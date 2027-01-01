package wiring

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

type bridgeQueue struct {
	pauses, finals, restores       int
	pauseErr, finalErr, restoreErr error
}

func (q *bridgeQueue) PauseTaxType(context.Context, pgx.Tx, registration.FilingPauseInstruction) error {
	q.pauses++
	return q.pauseErr
}

func (q *bridgeQueue) QueueFinalPeriodInstruction(context.Context, pgx.Tx, registration.FilingFinalPeriodInstruction) error {
	q.finals++
	return q.finalErr
}

func (q *bridgeQueue) QueueRestoreInstruction(context.Context, pgx.Tx, registration.FilingRestoreInstruction) error {
	q.restores++
	return q.restoreErr
}

type bridgeSink struct {
	ctx    context.Context
	events []filing.Event
	err    error
}

func (s *bridgeSink) Receive(ctx context.Context, destination string, event filing.Event) error {
	if destination != filing.Destination {
		return errors.New("unexpected destination")
	}
	s.ctx = ctx
	s.events = append(s.events, event)
	return s.err
}

func TestFilingInstructionBridgeForwardsDeliveredInstructions(t *testing.T) {
	t.Parallel()
	queue := &bridgeQueue{}
	sink := &bridgeSink{}
	bridge := newFilingInstructionBridge(queue, sink)
	pause := registration.FilingPauseInstruction{
		Reference: "pause-ref", Registration: "typereg-1", Instruction: "pause",
	}
	if err := bridge.PauseTaxType(t.Context(), nil, pause); err != nil {
		t.Fatalf("PauseTaxType: %v", err)
	}
	final := registration.FilingFinalPeriodInstruction{
		Reference: "truncate-ref", Targets: []registration.FilingPeriodTarget{{Registration: "typereg-1"}},
	}
	if err := bridge.QueueFinalPeriodInstruction(t.Context(), nil, final); err != nil {
		t.Fatalf("QueueFinalPeriodInstruction: %v", err)
	}
	if err := bridge.QueueRestoreInstruction(t.Context(), nil, registration.FilingRestoreInstruction{}); err != nil {
		t.Fatalf("QueueRestoreInstruction: %v", err)
	}
	if err := bridge.ReceiveRestoreInstruction(t.Context(), "restore-ref", registration.FilingRestoreInstruction{
		Reference: "restore-ref", Targets: []registration.FilingRestoreTarget{{Registration: "typereg-1"}},
	}); err != nil {
		t.Fatal(err)
	}
	prepared := false
	if err := bridge.ReceiveFinalPeriodInstruction(t.Context(), "truncate-ref", final,
		func(context.Context, registration.FilingFinalPeriodInstruction) error {
			prepared = true
			return nil
		}); err != nil {
		t.Fatalf("ReceiveFinalPeriodInstruction: %v", err)
	}
	if !prepared || queue.pauses != 1 || queue.finals != 1 || queue.restores != 1 {
		t.Fatalf("queue counts = %+v prepared=%v", queue, prepared)
	}
	if len(sink.events) != 3 {
		t.Fatalf("forwarded events = %d, want 3", len(sink.events))
	}
	wantTypes := []string{filing.EventTypePause, filing.EventTypeRestore, filing.EventTypeTruncate}
	for i, event := range sink.events {
		if event.Type != wantTypes[i] || event.Source != "urn:civiclevy:registry" || len(event.Data) == 0 {
			t.Fatalf("forwarded event %d = %+v, want %s", i, event, wantTypes[i])
		}
		var payload map[string]any
		if err := json.Unmarshal(event.Data, &payload); err != nil {
			t.Fatalf("decode forwarded event %d payload: %v", i, err)
		}
	}
}

func TestFilingInstructionBridgePropagatesErrorsAndSkipsEmptyTargets(t *testing.T) {
	t.Parallel()
	queueErr := errors.New("registry queue failed")
	sinkErr := errors.New("comparison failed")
	prepareErr := errors.New("prepare failed")
	queue := &bridgeQueue{pauseErr: queueErr, finalErr: queueErr, restoreErr: queueErr}
	sink := &bridgeSink{err: sinkErr}
	bridge := newFilingInstructionBridge(queue, sink)
	if err := bridge.PauseTaxType(t.Context(), nil, registration.FilingPauseInstruction{}); !errors.Is(err, queueErr) {
		t.Fatalf("PauseTaxType error = %v, want queue error", err)
	}
	if err := bridge.QueueFinalPeriodInstruction(t.Context(), nil, registration.FilingFinalPeriodInstruction{}); !errors.Is(err, queueErr) {
		t.Fatalf("QueueFinalPeriodInstruction error = %v, want queue error", err)
	}
	if err := bridge.QueueRestoreInstruction(t.Context(), nil, registration.FilingRestoreInstruction{}); !errors.Is(err, queueErr) {
		t.Fatalf("QueueRestoreInstruction error = %v, want queue error", err)
	}
	if err := bridge.ReceiveFinalPeriodInstruction(t.Context(), "truncate-ref",
		registration.FilingFinalPeriodInstruction{},
		func(context.Context, registration.FilingFinalPeriodInstruction) error { return prepareErr }); !errors.Is(err, prepareErr) {
		t.Fatalf("ReceiveFinalPeriodInstruction prepare error = %v, want prepare error", err)
	}
	if err := bridge.ReceiveRestoreInstruction(t.Context(), "restore-ref", registration.FilingRestoreInstruction{}); err != nil {
		t.Fatal(err)
	}
	if len(sink.events) != 0 {
		t.Fatalf("forwarded events for empty restore targets = %d, want 0", len(sink.events))
	}
	restore := registration.FilingRestoreInstruction{Targets: []registration.FilingRestoreTarget{{Registration: "typereg-1"}}}
	if err := bridge.ReceiveRestoreInstruction(t.Context(), "restore-ref", restore); !errors.Is(err, sinkErr) || sink.ctx != t.Context() {
		t.Fatalf("restore sink error = %v, want sink error with caller context", err)
	}
	queue.pauseErr, queue.finalErr, queue.restoreErr = nil, nil, nil
	if err := bridge.ReceiveFinalPeriodInstruction(t.Context(), "truncate-ref",
		registration.FilingFinalPeriodInstruction{},
		func(context.Context, registration.FilingFinalPeriodInstruction) error { return nil }); !errors.Is(err, sinkErr) {
		t.Fatalf("ReceiveFinalPeriodInstruction sink error = %v, want sink error", err)
	}
	if err := bridge.PauseTaxType(t.Context(), nil, registration.FilingPauseInstruction{}); !errors.Is(err, sinkErr) {
		t.Fatalf("PauseTaxType sink error = %v, want sink error", err)
	}
	noSink := newFilingInstructionBridge(queue, nil)
	if err := noSink.PauseTaxType(t.Context(), nil, registration.FilingPauseInstruction{}); err != nil {
		t.Fatalf("PauseTaxType without sink: %v", err)
	}
	if err := noSink.ReceiveFinalPeriodInstruction(t.Context(), "truncate-ref",
		registration.FilingFinalPeriodInstruction{}, nil); err != nil {
		t.Fatalf("ReceiveFinalPeriodInstruction without sink or prepare: %v", err)
	}
	if err := noSink.ReceiveRestoreInstruction(t.Context(), "restore-ref", registration.FilingRestoreInstruction{
		Targets: []registration.FilingRestoreTarget{{Registration: "typereg-1"}},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryFilingInstructionsStoreDelegatesWithTransactions(t *testing.T) {
	t.Parallel()
	queue := registryFilingInstructions{}
	if err := queue.PauseTaxType(t.Context(), nil, registration.FilingPauseInstruction{}); err == nil || !strings.Contains(err.Error(), "transaction unavailable") {
		t.Fatalf("PauseTaxType without transaction = %v", err)
	}
	if err := queue.QueueFinalPeriodInstruction(t.Context(), nil, registration.FilingFinalPeriodInstruction{}); err == nil || !strings.Contains(err.Error(), "transaction unavailable") {
		t.Fatalf("QueueFinalPeriodInstruction without transaction = %v", err)
	}
	if err := queue.QueueRestoreInstruction(t.Context(), nil, registration.FilingRestoreInstruction{}); err == nil || !strings.Contains(err.Error(), "transaction unavailable") {
		t.Fatalf("QueueRestoreInstruction without transaction = %v", err)
	}
}
