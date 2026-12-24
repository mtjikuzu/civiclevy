package wiring

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func TestBuildEventDeliveryRoutesInstructionsToFilingComparisons(t *testing.T) {
	t.Parallel()
	_, registry, filingStore := openModuleStores(t)
	dispatcher := buildFilingDispatcher(t, registry, filingStore, nil)
	resumption, err := outbox.AppendFilingResumption(t.Context(), registry, outbox.ReinstatementNotice{
		Registration:     "typereg-resume-wiring",
		Taxpayer:         "taxpayer-resume-wiring",
		TaxType:          "vat",
		RequestReference: "request-resume-wiring",
		EffectiveDate:    "2026-12-15",
		Actor:            "principal-checker-a",
		Office:           "A",
		RequestID:        "req-resume-wiring",
		Revision:         1,
		Time:             filingInboxInstant,
	})
	if err != nil {
		t.Fatalf("append resumption instruction: %v", err)
	}
	yearEnd, err := outbox.AppendYearEndChange(t.Context(), registry, outbox.YearEndChangeNotice{
		Amendment:        "app-year-end-wiring",
		Party:            "party-year-end-wiring",
		Taxpayer:         "taxpayer-year-end-wiring",
		PreviousYearEnd:  "12-31",
		NewYearEnd:       "06-30",
		TaxpayerRevision: 2,
		Time:             filingInboxInstant,
	})
	if err != nil {
		t.Fatalf("append year end instruction: %v", err)
	}
	if _, err := dispatcher.DispatchDue(t.Context()); err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	for _, event := range []outbox.Event{resumption, yearEnd} {
		record, found, err := dispatcher.Delivery(t.Context(), outbox.TaskDestinationFiling, event.ID)
		if err != nil || !found || record.State != delivery.StateAcknowledged {
			t.Fatalf("Filing delivery for %s = %+v found=%v err=%v", event.Type, record, found, err)
		}
	}
	rows, err := filingStore.Query(t.Context(),
		`SELECT instruction_kind, instruction_reference FROM derivation_comparison
		 WHERE instruction_reference = ANY($1) ORDER BY instruction_kind`,
		[]string{resumption.ID, yearEnd.ID})
	if err != nil {
		t.Fatalf("query recorded comparisons: %v", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var kind, reference string
		if err := rows.Scan(&kind, &reference); err != nil {
			t.Fatalf("scan recorded comparison: %v", err)
		}
		got = append(got, kind+":"+reference)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate recorded comparisons: %v", err)
	}
	want := []string{"resume:" + resumption.ID, "year_end:" + yearEnd.ID}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("recorded comparisons = %v, want %v", got, want)
	}
}
