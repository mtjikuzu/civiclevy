package registration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func e2jLoadYearEndEvent(t *testing.T, s *testServer, amendment string) outbox.Event {
	t.Helper()
	var raw []byte
	err := s.store.QueryRow(t.Context(),
		`SELECT envelope FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'request_reference' = $2
		 ORDER BY id LIMIT 1`,
		outbox.EventType(outbox.ActionYearEndChange), amendment).Scan(&raw)
	if err != nil {
		t.Fatalf("load year end outbox event: %v", err)
	}
	var event outbox.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("decode year end outbox event: %v", err)
	}
	return event
}

func TestE2jApprovedYearEndChangeReachesFilingTransitionalInstruction(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	base := e2gCompanyProfile("6201", "02-28", "1 Main St")
	approved := e2gApproveCompany(t, s, base)
	amendment := e2gCompanyAmendment(t, s, e2gCompanyProfile("6201", "12-31", "1 Main St"))

	first := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), approveBody(t, 1), "e2j-approve")
	assertStatus(t, first, http.StatusOK)
	replay := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), approveBody(t, 1), "e2j-approve")
	assertStatus(t, replay, http.StatusOK)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'request_reference' = $2`,
		outbox.EventType(outbox.ActionYearEndChange), amendment); got != 1 {
		t.Fatalf("year end outbox events = %d, want 1", got)
	}

	event := e2jLoadYearEndEvent(t, s, amendment)
	if event.Data.PreviousYearEnd != "02-28" || event.Data.NewYearEnd != "12-31" ||
		event.Data.TaxpayerRevision != 2 || event.Data.Revision != 2 ||
		event.Data.TaxpayerReference != approved.TaxpayerRef ||
		event.Data.RequestReference != amendment || event.Data.Destination != outbound.DestinationFiling ||
		event.Subject != outbox.YearEndChangeSubject(approved.TaxpayerRef) {
		t.Fatalf("year end outbox event = %+v", event)
	}

	consumer := NewYearEndFilingConsumer(s.store, clock.NewFixedClock(fixedInstant))
	if err := consumer.Receive(t.Context(), outbound.DestinationFiling, event); err != nil {
		t.Fatalf("first Filing delivery: %v", err)
	}
	if err := consumer.Receive(t.Context(), outbound.DestinationFiling, event); err != nil {
		t.Fatalf("replayed Filing delivery: %v", err)
	}
	if _, err := s.store.Exec(t.Context(),
		`DELETE FROM delivery_receiver_dedup WHERE receiver = $1 AND event_id = $2`,
		outbound.DestinationFiling, event.ID); err != nil {
		t.Fatalf("clear receiver dedup for instruction replay: %v", err)
	}
	if err := consumer.Receive(t.Context(), outbound.DestinationFiling, event); err != nil {
		t.Fatalf("instruction-level replay: %v", err)
	}

	instructions, err := consumer.Instructions(t.Context())
	if err != nil {
		t.Fatalf("list Filing instructions: %v", err)
	}
	if len(instructions) != 1 {
		t.Fatalf("Filing instructions = %+v, want exactly 1", instructions)
	}
	instruction := instructions[0]
	if instruction.Reference != amendment+"-filing-stub-period" ||
		instruction.EventID != event.ID || instruction.Amendment != amendment ||
		instruction.Taxpayer != approved.TaxpayerRef ||
		instruction.PreviousYearEnd != "02-28" || instruction.NewYearEnd != "12-31" ||
		instruction.TaxpayerRevision != 2 || instruction.Instruction != FilingInstructionYearEndStub {
		t.Fatalf("Filing stub instruction = %+v", instruction)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM year_end_filing_instruction WHERE event_id = $1`, event.ID); got != 1 {
		t.Fatalf("stored Filing instructions = %d, want 1", got)
	}
}

func TestE2jRolledBackApprovalDeliversNoFilingInstruction(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	base := e2gCompanyProfile("6201", "02-28", "1 Main St")
	e2gApproveCompany(t, s, base)
	amendment := e2gCompanyAmendment(t, s, e2gCompanyProfile("6201", "12-31", "1 Main St"))
	installTriggerFailure(t, s.store, "fail_e2j_approval", ActionApproved)

	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusInternalServerError)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'request_reference' = $2`,
		outbox.EventType(outbox.ActionYearEndChange), amendment); got != 0 {
		t.Fatalf("year end outbox events after rollback = %d, want 0", got)
	}
	consumer := NewYearEndFilingConsumer(s.store, clock.NewFixedClock(fixedInstant))
	instructions, err := consumer.Instructions(t.Context())
	if err != nil {
		t.Fatalf("list Filing instructions: %v", err)
	}
	if len(instructions) != 0 {
		t.Fatalf("Filing instructions after rollback = %+v, want none", instructions)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM year_end_filing_instruction`); got != 0 {
		t.Fatalf("stored Filing instructions after rollback = %d, want 0", got)
	}
}

func TestE2jFilingConsumerRejectsInvalidEventAndInstructionInputs(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	event := e2jAppendDirectYearEndEvent(t, s)
	e2jAssertConsumerRejectsBadInput(t, s, event)
	e2jAssertInstructionValidationErrors(t, s, event)
}

func e2jAppendDirectYearEndEvent(t *testing.T, s *testServer) outbox.Event {
	t.Helper()
	event, err := outbox.AppendYearEndChange(t.Context(), s.store, outbox.YearEndChangeNotice{
		Amendment:        "app-e2j-direct",
		Party:            "party-e2j-direct",
		Taxpayer:         "taxpayer-e2j-direct",
		PreviousYearEnd:  "02-28",
		NewYearEnd:       "12-31",
		TaxpayerRevision: 2,
		Time:             fixedInstant,
	})
	if err != nil {
		t.Fatalf("append direct year end event: %v", err)
	}
	return event
}

func e2jAssertConsumerRejectsBadInput(t *testing.T, s *testServer, event outbox.Event) {
	t.Helper()
	consumer := NewYearEndFilingConsumer(s.store, clock.NewFixedClock(fixedInstant))
	if err := consumer.Receive(t.Context(), "accounting", event); err == nil ||
		!strings.Contains(err.Error(), "received delivery for destination") {
		t.Fatalf("wrong destination error = %v", err)
	}
	broken := event
	broken.Data.NewYearEnd = ""
	if err := consumer.Receive(t.Context(), outbound.DestinationFiling, broken); err == nil {
		t.Fatal("broken year end event = nil, want error")
	}
	nilStore := NewYearEndFilingConsumer(nil, clock.NewFixedClock(fixedInstant))
	if _, err := nilStore.Instructions(t.Context()); err == nil ||
		!strings.Contains(err.Error(), "store unavailable") {
		t.Fatalf("nil store instructions error = %v", err)
	}
	if err := nilStore.Receive(t.Context(), outbound.DestinationFiling, event); err == nil {
		t.Fatal("nil store Receive = nil, want error")
	}
}

func e2jAssertInstructionValidationErrors(t *testing.T, s *testServer, event outbox.Event) {
	t.Helper()
	if err := recordYearEndFilingInstruction(t.Context(), nil, FilingYearEndInstruction{}); err == nil ||
		!strings.Contains(err.Error(), "transaction unavailable") {
		t.Fatalf("nil transaction error = %v", err)
	}
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordYearEndFilingInstruction(ctx, tx, FilingYearEndInstruction{}); err == nil ||
			!strings.Contains(err.Error(), "missing required field") {
			t.Fatalf("missing fields error = %v", err)
		}
		if err := recordYearEndFilingInstruction(ctx, tx, FilingYearEndInstruction{
			Reference: "r", EventID: event.ID, Amendment: "a", Taxpayer: "t",
			PreviousYearEnd: "02-28", NewYearEnd: "12-31", TaxpayerRevision: 2, Instruction: "pause",
		}); err == nil || !strings.Contains(err.Error(), "invalid instruction") {
			t.Fatalf("invalid instruction error = %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("instruction validation transaction: %v", err)
	}
}
