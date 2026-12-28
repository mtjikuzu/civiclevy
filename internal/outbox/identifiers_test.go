package outbox

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestDeregistrationCase302RecordsOneDebitPerTaxType(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	for _, kind := range []string{ActionDeregistrationStatement, ActionDeregistrationPaymentNotice} {
		for _, taxType := range []string{"vat", "income"} {
			notice := OwnerNotice{Request: "302", Owner: "owner", Kind: kind, TaxType: taxType, Time: outboxTime}
			for range 2 {
				_, err := AppendOwnerNotice(t.Context(), st, notice)
				requireNoError(t, "debit", err)
			}
		}
		var total, types int
		err := st.QueryRow(t.Context(), `SELECT count(*),count(DISTINCT data->>'tax_type') FROM domain_events_outbox WHERE data->>'case_reference'='302' AND event_type=$1`, EventType(kind)).Scan(&total, &types)
		requireNoError(t, "count", err)
		if total != 2 || types != 2 {
			t.Errorf("%s: got %d events for %d types, want two of each", kind, total, types)
		}
	}
}

func TestFilingIdentifiersByOperation(t *testing.T) {
	t.Parallel()
	event := Event{ID: "legacy", Type: EventType(ActionYearEndChange), Data: TransitionData{
		Target: "payer", Amendment: "change", Revision: 1, TaxpayerRevision: 1, PreviousYearEnd: "03-31", NewYearEnd: "06-30",
	}}
	change, err := ReadYearEndChange(event)
	requireNoError(t, "read year end", err)
	if change.Taxpayer != "payer" || change.Amendment != "change" {
		t.Fatalf("change = %+v", change)
	}
	event.Data.RequestReference = "other"
	if _, err := ReadYearEndChange(event); err == nil {
		t.Fatal("accepted conflicting amendment")
	}
	event.Type = EventType(ActionFilingRegistrationStart)
	event.Data = TransitionData{Action: ActionFilingRegistrationStart, Taxpayer: "payer", Registration: "reg", TaxType: "vat", EffectiveDate: "2026-06-01", Revision: 1}
	start, err := ReadFilingRegistrationStart(event)
	requireNoError(t, "start", err)
	if start.Registration != "reg" || start.Taxpayer != "payer" {
		t.Fatalf("start = %+v", start)
	}
	event.Data.Target = "other"
	if _, err := ReadFilingRegistrationStart(event); err == nil {
		t.Fatal("accepted conflicting taxpayer")
	}
	event.Type = EventType(ActionFilingResumption)
	event.Data.Action = ActionFilingResumption
	event.Data.Target = "reg"
	resume, err := ReadFilingResumption(event)
	requireNoError(t, "resume", err)
	if resume.Registration != "reg" {
		t.Fatalf("resumption = %+v", resume)
	}
	event.Data.RegistrationReference = "other"
	if _, err := ReadFilingResumption(event); err == nil {
		t.Fatal("accepted conflicting registration")
	}
}

func TestCredentialTargetIsNotTaxpayer(t *testing.T) {
	t.Parallel()
	event := Event{Type: EventType(ActionCertificateReplacement), Data: TransitionData{Target: "request", Taxpayer: "payer", CaseRef: "case"}}
	d, err := event.CanonicalData()
	requireNoError(t, "replacement", err)
	if d.TaxpayerReference != "payer" || d.CaseReference != "case" {
		t.Fatalf("data = %+v", d)
	}
	event.Data.CaseReference = "other"
	if _, err := event.CanonicalData(); err == nil {
		t.Fatal("accepted conflicting case")
	}
}

func TestTaskAliasesRejectConflicts(t *testing.T) {
	t.Parallel()
	data := TransitionData{CaseRef: "301", TaskAction: "refund", Destination: TaskDestinationAccounting, Registration: "reg", TaskPayload: &TaskPayload{Deadline: outboxTime}}
	p, err := data.canonicalTask()
	requireNoError(t, "legacy", err)
	if p.Registration != "reg" || p.Action != "refund" || p.CaseReference != "301" {
		t.Fatalf("task = %+v", p)
	}
	for _, payload := range []TaskPayload{{CaseReference: "302"}, {Action: "review"}, {Registration: "other"}} {
		payload.Deadline = outboxTime
		data.TaskPayload = &payload
		if _, err := data.canonicalTask(); err == nil {
			t.Fatalf("accepted conflict %+v", payload)
		}
	}
}

func TestDeregistrationDebitRequiresTaxType(t *testing.T) {
	t.Parallel()
	_, err := AppendOwnerNotice(t.Context(), nil, OwnerNotice{Request: "302", Owner: "owner", Kind: ActionDeregistrationPaymentNotice, Time: outboxTime})
	if err == nil {
		t.Fatal("accepted untyped debit")
	}
}
