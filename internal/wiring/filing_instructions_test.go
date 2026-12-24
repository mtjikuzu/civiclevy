package wiring

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

type bridgeSim struct {
	pauses, finals, restores, deliveredFinals, deliveredRestores int
	queryErr                                                     error
	pauseErr, finalErr, restoreErr, deliveryErr                  error
}

func (s *bridgeSim) UnpostedReturns(context.Context, registration.UnpostedReturnsQuery) ([]registration.UnpostedReturn, error) {
	if s.queryErr != nil {
		return nil, s.queryErr
	}
	return []registration.UnpostedReturn{{Obligation: "obligation-1"}}, nil
}

func (s *bridgeSim) PauseTaxType(context.Context, pgx.Tx, registration.FilingPauseInstruction) error {
	s.pauses++
	return s.pauseErr
}

func (s *bridgeSim) QueueFinalPeriodInstruction(context.Context, pgx.Tx, registration.FilingFinalPeriodInstruction) error {
	s.finals++
	return s.finalErr
}

func (s *bridgeSim) QueueRestoreInstruction(context.Context, pgx.Tx, registration.FilingRestoreInstruction) error {
	s.restores++
	return s.restoreErr
}

func (s *bridgeSim) ReceiveRestoreInstruction(string, registration.FilingRestoreInstruction) {
	s.deliveredRestores++
}

func (s *bridgeSim) ReceiveFinalPeriodInstruction(ctx context.Context, _ string,
	_ registration.FilingFinalPeriodInstruction,
	prepare func(context.Context, registration.FilingFinalPeriodInstruction) error,
) error {
	s.deliveredFinals++
	if s.deliveryErr != nil {
		return s.deliveryErr
	}
	return prepare(ctx, registration.FilingFinalPeriodInstruction{})
}

type bridgeSink struct {
	events []filing.Event
	err    error
}

func (s *bridgeSink) Receive(_ context.Context, destination string, event filing.Event) error {
	if destination != filing.Destination {
		return errors.New("unexpected destination")
	}
	s.events = append(s.events, event)
	return s.err
}

func TestFilingInstructionBridgeForwardsDeliveredInstructions(t *testing.T) {
	t.Parallel()
	sim := &bridgeSim{}
	sink := &bridgeSink{}
	bridge := newFilingInstructionBridge(sim, sink)
	if _, err := bridge.UnpostedReturns(t.Context(), registration.UnpostedReturnsQuery{TaxType: "vat"}); err != nil {
		t.Fatalf("UnpostedReturns: %v", err)
	}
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
	bridge.ReceiveRestoreInstruction("restore-ref", registration.FilingRestoreInstruction{
		Reference: "restore-ref", Targets: []registration.FilingRestoreTarget{{Registration: "typereg-1"}},
	})
	prepared := false
	if err := bridge.ReceiveFinalPeriodInstruction(t.Context(), "truncate-ref", final,
		func(context.Context, registration.FilingFinalPeriodInstruction) error {
			prepared = true
			return nil
		}); err != nil {
		t.Fatalf("ReceiveFinalPeriodInstruction: %v", err)
	}
	if !prepared || sim.pauses != 1 || sim.finals != 1 || sim.restores != 1 ||
		sim.deliveredFinals != 1 || sim.deliveredRestores != 1 {
		t.Fatalf("sim counts = %+v prepared=%v", sim, prepared)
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
	simErr := errors.New("simulated adapter failed")
	sinkErr := errors.New("comparison failed")
	sim := &bridgeSim{pauseErr: simErr, finalErr: simErr, restoreErr: simErr, deliveryErr: simErr}
	sink := &bridgeSink{err: sinkErr}
	bridge := newFilingInstructionBridge(sim, sink)
	if err := bridge.PauseTaxType(t.Context(), nil, registration.FilingPauseInstruction{}); !errors.Is(err, simErr) {
		t.Fatalf("PauseTaxType error = %v, want simulated error", err)
	}
	if err := bridge.QueueFinalPeriodInstruction(t.Context(), nil, registration.FilingFinalPeriodInstruction{}); !errors.Is(err, simErr) {
		t.Fatalf("QueueFinalPeriodInstruction error = %v, want simulated error", err)
	}
	if err := bridge.QueueRestoreInstruction(t.Context(), nil, registration.FilingRestoreInstruction{}); !errors.Is(err, simErr) {
		t.Fatalf("QueueRestoreInstruction error = %v, want simulated error", err)
	}
	if err := bridge.ReceiveFinalPeriodInstruction(t.Context(), "truncate-ref",
		registration.FilingFinalPeriodInstruction{},
		func(context.Context, registration.FilingFinalPeriodInstruction) error { return nil }); !errors.Is(err, simErr) {
		t.Fatalf("ReceiveFinalPeriodInstruction error = %v, want simulated error", err)
	}
	bridge.ReceiveRestoreInstruction("restore-ref", registration.FilingRestoreInstruction{})
	if len(sink.events) != 0 {
		t.Fatalf("forwarded events for empty restore targets = %d, want 0", len(sink.events))
	}
	sim.deliveryErr = nil
	if err := bridge.ReceiveFinalPeriodInstruction(t.Context(), "truncate-ref",
		registration.FilingFinalPeriodInstruction{},
		func(context.Context, registration.FilingFinalPeriodInstruction) error { return nil }); !errors.Is(err, sinkErr) {
		t.Fatalf("ReceiveFinalPeriodInstruction sink error = %v, want sink error", err)
	}
	sim.pauseErr = nil
	if err := bridge.PauseTaxType(t.Context(), nil, registration.FilingPauseInstruction{}); !errors.Is(err, sinkErr) {
		t.Fatalf("PauseTaxType sink error = %v, want sink error", err)
	}
	sim.queryErr = errors.New("query failed")
	if _, err := bridge.UnpostedReturns(t.Context(), registration.UnpostedReturnsQuery{}); err == nil {
		t.Fatal("UnpostedReturns error = nil, want query failure")
	}
	noSink := newFilingInstructionBridge(sim, nil)
	if err := noSink.PauseTaxType(t.Context(), nil, registration.FilingPauseInstruction{}); err != nil {
		t.Fatalf("PauseTaxType without sink: %v", err)
	}
	if err := noSink.ReceiveFinalPeriodInstruction(t.Context(), "truncate-ref",
		registration.FilingFinalPeriodInstruction{},
		func(context.Context, registration.FilingFinalPeriodInstruction) error { return nil }); err != nil {
		t.Fatalf("ReceiveFinalPeriodInstruction without sink: %v", err)
	}
	noSink.ReceiveRestoreInstruction("restore-ref", registration.FilingRestoreInstruction{
		Targets: []registration.FilingRestoreTarget{{Registration: "typereg-1"}},
	})
}
