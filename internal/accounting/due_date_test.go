package accounting

import (
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestDueDateChangeOnlyRecordsOnceForAnAssessedObligation(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	receiver := DueDateReceiver{Store: f.store, Clock: f.Clock,
		ObligationReference: func(registration, returnType, start string) string {
			return registration + "/" + returnType + "/" + start
		}}
	change := dueDateChange{
		PayloadSchema:   domain.VersionOne("ObligationDueDateChanged"),
		Obligation:      receiver.ObligationReference(f.Registration, "vat_monthly", "2026-01-01"),
		PreviousDueDate: "2026-02-20", NewDueDate: "2026-02-25", Cause: "extension",
	}
	send := func(id string, event dueDateChange) {
		t.Helper()
		if err := receiver.Receive(t.Context(), id, f.Registration, handoffJSON(t, event)); err != nil {
			t.Fatal(err)
		}
	}
	const early = "before-handoff"
	other := f.Handoff("OTHER", 10)
	other["return_type"] = "other_return"
	f.post(t, other)
	send(early, change)
	var empty bool
	err := f.store.QueryRow(t.Context(), `SELECT NOT EXISTS (SELECT FROM inbox_event)
		AND (SELECT count(*) FROM liability_due_date)=1`).Scan(&empty)
	if err != nil || !empty {
		t.Fatalf("unmatched change retained, err = %v", err)
	}
	payload := f.Handoff("ASSESSED", 100)
	payload["due_date"] = change.NewDueDate
	f.post(t, payload)
	send(early, change)
	next := change
	next.PreviousDueDate, next.NewDueDate = change.NewDueDate, "2026-03-10"
	send("change", next)
	send("change", next)
	send(early, change)
	var ok bool
	err = f.store.QueryRow(t.Context(), `SELECT count(*)=3 AND count(*) FILTER (
		WHERE l.origin_reference='vat_monthly' AND d.due_on='2026-03-10')=1
		FROM liability_due_date d JOIN liability l ON l.id=d.liability_id`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("expected just one extension on the matching liability, err = %v", err)
	}
}

func TestDueDateChangeRequiresFilingV1Facts(t *testing.T) {
	t.Parallel()
	receiver := DueDateReceiver{}
	for _, raw := range []string{
		`{`, `{}`, `{"schema_id":"Other","schema_version":1}`,
		`{"schema_id":"ObligationDueDateChanged","schema_version":1,"obligation":"O","previous_due_date":"2026-02-25","new_due_date":"2026-02-30","cause":"extension"}`,
		`{"schema_id":"ObligationDueDateChanged","schema_version":1,"obligation":"O","previous_due_date":"2026-02-25","new_due_date":"2026-03-10","cause":"other"}`,
	} {
		if err := receiver.Receive(t.Context(), "id", "reg", []byte(raw)); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("change %s = %v", raw, err)
		}
	}
	future := []byte(`{"schema_id":"ObligationDueDateChanged","schema_version":2}`)
	if err := receiver.Receive(t.Context(), "id", "reg", future); !errors.Is(err, domain.ErrUnknownVersion) {
		t.Fatalf("future schema = %v", err)
	}
}
