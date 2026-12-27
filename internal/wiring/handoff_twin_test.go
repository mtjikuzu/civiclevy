package wiring

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	simulated "github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

var twinInstant = time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)

const (
	twinCurrency   = "example"
	twinTaxType    = "vat"
	twinReturnType = "vat_return"

	twinPeriodStart = "2026-12-01"
	twinPeriodEnd   = "2027-01-01"
	twinDueDate     = "2027-01-20"
	twinFiledOn     = "2027-01-05"

	twinAmountBase    = "100.00"
	twinAmountRestore = "123.45"
	twinAmountDeemed  = "8000.00"
	twinAmountLarge   = "15000.00"

	twinSeqFirst         = "FIRST"
	twinSeqRetry         = "RETRY"
	twinSeqChanged       = "CHANGED"
	twinSeqSupersede     = "SUPERSEDE"
	twinSeqCancel        = "CANCEL"
	twinSeqRestore       = "RESTORE"
	twinSeqDeemed        = "DEEMED"
	twinSeqReverseBefore = "REVERSE-BEFORE"
	twinSeqDoubleReverse = "DOUBLE-REVERSE"
	twinSeqZero          = "ZERO"
	twinSeqNegative      = "NEGATIVE"
)

type handoffTwinStep struct {
	name    string
	input   filing.HandoffRequestInput
	outcome string
	reason  string
}

type handoffTwinSequence struct {
	name  string
	steps []handoffTwinStep
}

type handoffTwinReply struct {
	HandoffReference string
	Outcome          string
	Reason           string
	Applied          []string
}

func twinHandoffInput(sequence, token, cause string, entries []filing.HandoffEntryInput) filing.HandoffRequestInput {
	return filing.HandoffRequestInput{
		HandoffReference:      "HND-" + sequence + "-" + token,
		RegistrationReference: "CLREG-TWIN-" + sequence,
		TaxpayerReference:     "TP-TWIN-" + sequence,
		TaxType:               twinTaxType,
		ReturnReference:       "RET-" + sequence,
		ReturnType:            twinReturnType,
		PeriodStart:           twinPeriodStart,
		PeriodEnd:             twinPeriodEnd,
		Cause:                 cause,
		Entries:               entries,
		DueDate:               twinDueDate,
		StatutoryDueDate:      twinDueDate,
		FiledAt:               twinInstant,
		FiledOn:               twinFiledOn,
		FirstFiledOn:          twinFiledOn,
	}
}

func twinPost(version, sequence int, amount string) filing.HandoffEntryInput {
	return filing.HandoffEntryInput{
		Kind: filing.HandoffEntryPost, VersionNo: version, Sequence: sequence,
		Amount: amount, Currency: twinCurrency,
	}
}

func twinReverse(sequence int, amount, reverses string) filing.HandoffEntryInput {
	return filing.HandoffEntryInput{
		Kind: filing.HandoffEntryReverse, VersionNo: 1, Sequence: sequence,
		Amount: amount, Currency: twinCurrency, Reverses: reverses,
	}
}

func twinPostReference(sequence string) string {
	return fmt.Sprintf("RET-%s/v1/post/1", sequence)
}

func handoffTwinSequences() []handoffTwinSequence {
	retryRequest := twinHandoffInput(twinSeqRetry, "1", filing.HandoffCauseFirstPosting,
		[]filing.HandoffEntryInput{twinPost(1, 1, "1200.00")})
	reverseBeforeRequest := twinHandoffInput(twinSeqReverseBefore, "1", filing.HandoffCauseSupersede,
		[]filing.HandoffEntryInput{
			twinReverse(1, twinAmountBase,
				twinPostReference(twinSeqReverseBefore)),
			twinPost(2, 1, "200.00"),
		})
	deemedFirst := twinHandoffInput(twinSeqDeemed, "1", filing.HandoffCauseFirstPosting,
		[]filing.HandoffEntryInput{twinPost(1, 1, twinAmountDeemed)})
	deemedFirst.Lateness.Deemed = true
	zeroFirst := twinHandoffInput(twinSeqZero, "1", filing.HandoffCauseFirstPosting,
		[]filing.HandoffEntryInput{twinPost(1, 1, "0.00")})
	zeroFirst.Lateness.Nil = true
	return []handoffTwinSequence{
		{
			name: "first posting",
			steps: []handoffTwinStep{{
				name: "post",
				input: twinHandoffInput(twinSeqFirst, "1", filing.HandoffCauseFirstPosting,
					[]filing.HandoffEntryInput{twinPost(1, 1, twinAmountLarge)}),
				outcome: simulated.OutcomeAcknowledged,
			}},
		},
		{
			name: "retry",
			steps: []handoffTwinStep{
				{
					name:    "first delivery",
					input:   retryRequest,
					outcome: simulated.OutcomeAcknowledged,
				},
				{
					name:    "identical retry",
					input:   retryRequest,
					outcome: simulated.OutcomeAcknowledged,
				},
			},
		},
		{
			name: "changed content",
			steps: []handoffTwinStep{
				{
					name: "first delivery",
					input: twinHandoffInput(twinSeqChanged, "1", filing.HandoffCauseFirstPosting,
						[]filing.HandoffEntryInput{twinPost(1, 1, "1000.00")}),
					outcome: simulated.OutcomeAcknowledged,
				},
				{
					name: "changed handoff content",
					input: twinHandoffInput(twinSeqChanged, "1", filing.HandoffCauseFirstPosting,
						[]filing.HandoffEntryInput{twinPost(1, 1, "1000.01")}),
					outcome: simulated.OutcomeRefused,
					reason:  simulated.ReasonHandoffReferenceConflict,
				},
				{
					name: "changed business content",
					input: twinHandoffInput(twinSeqChanged, "2", filing.HandoffCauseFirstPosting,
						[]filing.HandoffEntryInput{twinPost(1, 1, "1000.02")}),
					outcome: simulated.OutcomeRefused,
					reason:  simulated.ReasonBusinessReferenceConflict,
				},
			},
		},
		{
			name: "supersede",
			steps: []handoffTwinStep{
				{
					name: "standing version",
					input: twinHandoffInput(twinSeqSupersede, "1", filing.HandoffCauseFirstPosting,
						[]filing.HandoffEntryInput{twinPost(1, 1, twinAmountLarge)}),
					outcome: simulated.OutcomeAcknowledged,
				},
				{
					name: "replacement",
					input: twinHandoffInput(twinSeqSupersede, "2", filing.HandoffCauseSupersede,
						[]filing.HandoffEntryInput{
							twinReverse(1, twinAmountLarge,
								twinPostReference(twinSeqSupersede)),
							twinPost(2, 1, "16500.00"),
						}),
					outcome: simulated.OutcomeAcknowledged,
				},
			},
		},
		{
			name: "cancel",
			steps: []handoffTwinStep{
				{
					name: "standing version",
					input: twinHandoffInput(twinSeqCancel, "1", filing.HandoffCauseFirstPosting,
						[]filing.HandoffEntryInput{twinPost(1, 1, "500.00")}),
					outcome: simulated.OutcomeAcknowledged,
				},
				{
					name: "cancellation",
					input: twinHandoffInput(twinSeqCancel, "2", filing.HandoffCauseCancel,
						[]filing.HandoffEntryInput{twinReverse(1, "500.00",
							twinPostReference(twinSeqCancel))}),
					outcome: simulated.OutcomeAcknowledged,
				},
			},
		},
		{
			name: "restore",
			steps: []handoffTwinStep{
				{
					name: "standing version",
					input: twinHandoffInput(twinSeqRestore, "1", filing.HandoffCauseFirstPosting,
						[]filing.HandoffEntryInput{twinPost(1, 1, twinAmountRestore)}),
					outcome: simulated.OutcomeAcknowledged,
				},
				{
					name: "cancellation",
					input: twinHandoffInput(twinSeqRestore, "2", filing.HandoffCauseCancel,
						[]filing.HandoffEntryInput{twinReverse(1, twinAmountRestore,
							twinPostReference(twinSeqRestore))}),
					outcome: simulated.OutcomeAcknowledged,
				},
				{
					name: "restoration",
					input: twinHandoffInput(twinSeqRestore, "3", filing.HandoffCauseRestore,
						[]filing.HandoffEntryInput{twinPost(1, 2, twinAmountRestore)}),
					outcome: simulated.OutcomeAcknowledged,
				},
			},
		},
		{
			name: "deemed replacement",
			steps: []handoffTwinStep{
				{
					name:    "deemed assessment",
					input:   deemedFirst,
					outcome: simulated.OutcomeAcknowledged,
				},
				{
					name: "filed replacement",
					input: twinHandoffInput(twinSeqDeemed, "2", filing.HandoffCauseDeemedReplacement,
						[]filing.HandoffEntryInput{
							twinReverse(1, twinAmountDeemed,
								twinPostReference(twinSeqDeemed)),
							twinPost(2, 1, "3000.00"),
						}),
					outcome: simulated.OutcomeAcknowledged,
				},
			},
		},
		{
			name: "reverse before post",
			steps: []handoffTwinStep{
				{
					name:    "replacement before post",
					input:   reverseBeforeRequest,
					outcome: simulated.OutcomeRefused,
					reason:  simulated.ReasonReversalTargetNotPosted,
				},
				{
					name: "original posting",
					input: twinHandoffInput(twinSeqReverseBefore, "2", filing.HandoffCauseFirstPosting,
						[]filing.HandoffEntryInput{twinPost(1, 1, twinAmountBase)}),
					outcome: simulated.OutcomeAcknowledged,
				},
				{
					name:    "retried replacement",
					input:   reverseBeforeRequest,
					outcome: simulated.OutcomeAcknowledged,
				},
			},
		},
		{
			name: "double reverse",
			steps: []handoffTwinStep{
				{
					name: "standing version",
					input: twinHandoffInput(twinSeqDoubleReverse, "1", filing.HandoffCauseFirstPosting,
						[]filing.HandoffEntryInput{twinPost(1, 1, "750.00")}),
					outcome: simulated.OutcomeAcknowledged,
				},
				{
					name: "first cancellation",
					input: twinHandoffInput(twinSeqDoubleReverse, "2", filing.HandoffCauseCancel,
						[]filing.HandoffEntryInput{twinReverse(1, "750.00",
							twinPostReference(twinSeqDoubleReverse))}),
					outcome: simulated.OutcomeAcknowledged,
				},
				{
					name: "second cancellation",
					input: twinHandoffInput(twinSeqDoubleReverse, "3", filing.HandoffCauseCancel,
						[]filing.HandoffEntryInput{twinReverse(2, "750.00",
							twinPostReference(twinSeqDoubleReverse))}),
					outcome: simulated.OutcomeRefused,
					reason:  simulated.ReasonReversalAlreadyApplied,
				},
			},
		},
		{
			name: "zero",
			steps: []handoffTwinStep{{
				name:    "nil assessment",
				input:   zeroFirst,
				outcome: simulated.OutcomeAcknowledged,
			}},
		},
		{
			name: "negative",
			steps: []handoffTwinStep{{
				name: "credit assessment",
				input: twinHandoffInput(twinSeqNegative, "1", filing.HandoffCauseFirstPosting,
					[]filing.HandoffEntryInput{twinPost(1, 1, "-500.00")}),
				outcome: simulated.OutcomeAcknowledged,
			}},
		},
	}
}

// Stated exceptions outside the step verdict, reason and applied references:
// journal references differ by design until the import, and a repeated
// identical refusal keeps the simulation's deterministic outbox event identity
// while the real receiver publishes a fresh event each time (A1x).
func TestHandoffContractTwin(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(twinInstant)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	_, _, _, st := openAccountingModuleStores(t)
	if err := accounting.LoadChart(t.Context(), st, pack.Accounting.Chart); err != nil {
		t.Fatalf("load chart: %v", err)
	}
	service, err := accountingMovements(st, c, pack)
	if err != nil {
		t.Fatalf("configure accounting movements: %v", err)
	}
	if err := storetest.EnableAccountingSimulation(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	simulatedReceiver := simulated.NewReceiver(st, c)
	realReceiver := accounting.HandoffReceiver{
		Store: st, Intake: accounting.HandoffIntake{Pack: pack, Clock: c}, Service: service,
	}
	for _, sequence := range handoffTwinSequences() {
		for _, step := range sequence.steps {
			runHandoffTwinStep(t, st, simulatedReceiver, realReceiver, sequence.name, step)
		}
	}
}

func TestHandoffContractTwinRefusalReasons(t *testing.T) {
	t.Parallel()
	shared := []string{
		simulated.ReasonBusinessReferenceConflict,
		simulated.ReasonHandoffReferenceConflict,
		simulated.ReasonReversalAlreadyApplied,
		simulated.ReasonReversalTargetNotPosted,
	}
	// Added by the real intake's pack validation (A1f); the simulation has no
	// pack and does not raise them. Every other difference is a mismatch.
	realOnly := []string{
		"amount_scale_invalid",
		"currency_not_ledger_currency",
		"period_invalid",
		"tax_type_unknown",
	}
	if got := sortedCopy(simulated.HandoffRefusalReasons()); !slices.Equal(got, shared) {
		t.Fatalf("simulated refusal reasons = %v, want %v", got, shared)
	}
	wantReal := sortedCopy(append(slices.Clone(shared), realOnly...))
	if got := sortedCopy(accounting.HandoffRefusalReasons()); !slices.Equal(got, wantReal) {
		t.Fatalf("real refusal reasons = %v, want %v", got, wantReal)
	}
	exercised := map[string]bool{}
	for _, sequence := range handoffTwinSequences() {
		for _, step := range sequence.steps {
			if step.outcome == simulated.OutcomeRefused {
				exercised[step.reason] = true
			}
		}
	}
	tableReasons := make([]string, 0, len(exercised))
	for reason := range exercised {
		tableReasons = append(tableReasons, reason)
	}
	if got := sortedCopy(tableReasons); !slices.Equal(got, shared) {
		t.Fatalf("twin table refusal reasons = %v, want every shared reason %v", got, shared)
	}
}

func runHandoffTwinStep(t *testing.T, st *store.Store, simulatedReceiver *simulated.Receiver,
	realReceiver accounting.HandoffReceiver, sequence string, step handoffTwinStep,
) {
	t.Helper()
	payload, err := filing.BuildLiabilityHandoffRequested(step.input)
	if err != nil {
		t.Fatalf("%s/%s: build handoff: %v", sequence, step.name, err)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("%s/%s: encode handoff: %v", sequence, step.name, err)
	}
	want := handoffTwinReply{
		HandoffReference: payload.HandoffReference,
		Outcome:          step.outcome,
		Reason:           step.reason,
	}
	if step.outcome == simulated.OutcomeAcknowledged {
		for _, entry := range payload.Entries {
			want.Applied = append(want.Applied, entry.BusinessReference)
		}
	}
	reply, err := simulatedReceiver.Apply(t.Context(), simulated.FilingSource, raw)
	if err != nil {
		t.Fatalf("%s/%s: simulated receiver: %v", sequence, step.name, err)
	}
	simulatedSeen := simulatedHandoffReply(reply)
	assertHandoffTwinReply(t, sequence, step.name, "simulated", simulatedSeen, want)

	var mark int64
	if err := st.QueryRow(t.Context(), `SELECT COALESCE(max(id), 0) FROM accounting.outbox`).Scan(&mark); err != nil {
		t.Fatalf("%s/%s: mark outbox: %v", sequence, step.name, err)
	}
	event := delivery.Event{
		Source: simulated.FilingSource, Type: simulated.FilingHandoffRequestedType, Data: raw,
	}
	if err := realReceiver.SendEvent(t.Context(), simulated.Destination, event); err != nil {
		t.Fatalf("%s/%s: real receiver: %v", sequence, step.name, err)
	}
	realSeen := realHandoffReply(t, st, mark, sequence, step.name)
	assertHandoffTwinReply(t, sequence, step.name, "real", realSeen, want)
	if !reflect.DeepEqual(realSeen, simulatedSeen) {
		t.Fatalf("%s/%s: replies differ: simulated=%+v real=%+v",
			sequence, step.name, simulatedSeen, realSeen)
	}
}

func simulatedHandoffReply(reply simulated.Reply) handoffTwinReply {
	out := handoffTwinReply{
		HandoffReference: reply.HandoffReference,
		Outcome:          reply.Outcome,
		Reason:           reply.Reason,
	}
	if reply.Outcome == simulated.OutcomeAcknowledged {
		out.Reason = ""
		out.Applied = reply.BusinessReferences
	}
	return out
}

func realHandoffReply(t *testing.T, st *store.Store, mark int64, sequence, step string) handoffTwinReply {
	t.Helper()
	rows, err := st.Query(t.Context(), `SELECT event_type, data FROM accounting.outbox
		WHERE id > $1 AND event_type IN ($2, $3) ORDER BY id`,
		mark,
		accountingcontract.EventType(simulated.ActionLiabilityHandoffAcknowledged),
		accountingcontract.EventType(simulated.ActionLiabilityHandoffRefused))
	if err != nil {
		t.Fatalf("%s/%s: read real reply: %v", sequence, step, err)
	}
	defer rows.Close()
	var replies []handoffTwinReply
	for rows.Next() {
		var eventType string
		var data []byte
		if err := rows.Scan(&eventType, &data); err != nil {
			t.Fatalf("%s/%s: scan real reply: %v", sequence, step, err)
		}
		reply, err := decodeHandoffTwinReply(eventType, data)
		if err != nil {
			t.Fatalf("%s/%s: decode real reply: %v", sequence, step, err)
		}
		replies = append(replies, reply)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s/%s: iterate real reply: %v", sequence, step, err)
	}
	if len(replies) != 1 {
		t.Fatalf("%s/%s: real replies = %+v, want 1", sequence, step, replies)
	}
	return replies[0]
}

func decodeHandoffTwinReply(eventType string, data []byte) (handoffTwinReply, error) {
	switch eventType {
	case accountingcontract.EventType(simulated.ActionLiabilityHandoffAcknowledged):
		var acknowledged accounting.LiabilityHandoffAcknowledged
		if err := json.Unmarshal(data, &acknowledged); err != nil {
			return handoffTwinReply{}, err
		}
		return handoffTwinReply{
			HandoffReference: acknowledged.HandoffReference,
			Outcome:          simulated.OutcomeAcknowledged,
			Applied:          acknowledged.BusinessReferences,
		}, nil
	case accountingcontract.EventType(simulated.ActionLiabilityHandoffRefused):
		var refused accounting.LiabilityHandoffRefused
		if err := json.Unmarshal(data, &refused); err != nil {
			return handoffTwinReply{}, err
		}
		return handoffTwinReply{
			HandoffReference: refused.HandoffReference,
			Outcome:          simulated.OutcomeRefused,
			Reason:           refused.Reason,
		}, nil
	default:
		return handoffTwinReply{}, fmt.Errorf("unexpected handoff reply event type %q", eventType)
	}
}

func assertHandoffTwinReply(t *testing.T, sequence, step, receiver string, got, want handoffTwinReply) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s/%s: %s reply = %+v, want %+v", sequence, step, receiver, got, want)
	}
}

func sortedCopy(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}
